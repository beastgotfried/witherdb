package codeindex

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

const maxImportFiles = 256

type observedFile struct {
	hash    string
	present bool
}
type readBudget struct {
	bytes, files int
	reads        map[string]observedFile
	directories  map[string][]string
	parsers      *parsers
}

func (b *readBudget) read(ctx context.Context, root, name string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if b.files <= 0 {
		return nil, false, ErrBudget
	}
	b.files--
	data, ok, err := readSourceLimit(root, name, b.bytes)
	b.bytes -= len(data)
	if err == nil {
		observed := observedFile{hash: digest(data), present: ok}
		if previous, exists := b.reads[name]; exists && previous != observed {
			return nil, false, ErrChanged
		}
		b.reads[name] = observed
	}
	return data, ok, err
}
func (b *readBudget) verify(ctx context.Context, root string) error {
	for name, expected := range b.reads {
		if err := ctx.Err(); err != nil {
			return err
		}
		if b.files <= 0 {
			return ErrBudget
		}
		b.files--
		data, ok, err := readSourceLimit(root, name, b.bytes)
		b.bytes -= len(data)
		if err != nil {
			return err
		}
		if ok != expected.present || digest(data) != expected.hash {
			return ErrChanged
		}
	}
	for dir, expected := range b.directories {
		names, err := readDirectory(root, dir)
		if err != nil {
			return err
		}
		sort.Strings(names)
		if strings.Join(names, "\x00") != strings.Join(expected, "\x00") {
			return ErrChanged
		}
	}
	return nil
}

type storedFile struct {
	name, hash, lang string
	facts            facts
}

func lookup(ctx context.Context, tx *sql.Tx, project, root, name string, p *parsers) (storedFile, error) {
	var f storedFile
	var data []byte
	err := tx.QueryRowContext(ctx, `SELECT p.path,f.content_hash,f.language,f.facts FROM code_files p
 JOIN code_facts f ON f.id=p.fact_id WHERE p.project=$1 AND p.root=$2 AND p.path=$3
 AND NOT p.deleted AND f.parser_version=$4`, project, privacy.PathID(root), name, p.version(name)).Scan(&f.name, &f.hash, &f.lang, &data)
	if err != nil {
		return f, err
	}
	err = json.Unmarshal(data, &f.facts)
	return f, err
}

func fresh(ctx context.Context, root string, f storedFile, budget *readBudget) ([]byte, bool, error) {
	data, ok, err := budget.read(ctx, root, f.name)
	if err != nil || !ok {
		return nil, false, err
	}
	return data, digest(data) == f.hash, nil
}

// Resolve never parses source. It reads a bounded file and verifies its hash
// before using cached declarations. Symbols use "relative/file.go:Receiver.Name".
func Resolve(ctx context.Context, db *sql.DB, project, root, filePath string, line, column int) (Scope, error) {
	scope, err := resolveScope(ctx, db, project, root, filePath, line, column)
	if (errors.Is(err, ErrBudget) || errors.Is(err, ErrChanged)) && len(scope.Files) > 0 {
		return Scope{Files: scope.Files[:1], Symbols: []string{}, Partial: true}, nil
	}
	return scope, err
}

func resolveScope(ctx context.Context, db *sql.DB, project, root, filePath string, line, column int) (Scope, error) {
	budget := &readBudget{bytes: 16 << 20, files: 512, reads: map[string]observedFile{}, directories: map[string][]string{}}
	result := Scope{Files: []string{}, Symbols: []string{}, Partial: true}
	if err := validate(project, db); err != nil {
		return result, err
	}
	canonical, err := canonicalRoot(root)
	if err != nil {
		return result, err
	}
	budget.parsers = newParsers(canonical)
	if filepath.IsAbs(filePath) {
		filePath, err = filepath.Rel(canonical, filePath)
		if err != nil {
			return result, err
		}
	}
	filePath = filepath.ToSlash(filepath.Clean(filePath))
	if !validPath(filePath) {
		return result, errors.New("code index: path must be relative to the worktree")
	}
	result.Files = append(result.Files, filePath)
	if ignored(filePath) {
		return result, nil
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	target, err := lookup(ctx, tx, project, canonical, filePath, budget.parsers)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	data, ok, err := fresh(ctx, canonical, target, budget)
	if err != nil {
		return result, err
	}
	if !ok || target.lang != language(filePath) || (target.lang != "go" && target.lang != "python" && target.lang != "typescript") || target.facts.Partial {
		return result, nil
	}
	at, ok := sourceOffset(data, target.lang, line, column)
	if !ok {
		return result, nil
	}
	result.Partial = false
	var enclosing *Declaration
	ambiguous := false
	for i := range target.facts.Declarations {
		declaration := &target.facts.Declarations[i]
		if at < declaration.Start.Offset || at >= declaration.End.Offset {
			continue
		}
		size := declaration.End.Offset - declaration.Start.Offset
		if enclosing == nil || size < enclosing.End.Offset-enclosing.Start.Offset {
			enclosing = declaration
			ambiguous = false
		} else if size == enclosing.End.Offset-enclosing.Start.Offset {
			ambiguous = true
		}
	}
	if enclosing != nil {
		matches := 0
		for _, declaration := range target.facts.Declarations {
			if declaration.Name == enclosing.Name {
				matches++
			}
		}
		ambiguous = ambiguous || target.lang == "go" && matches > 1 || enclosing.Name == "_"
	}
	if ambiguous {
		result.Partial = true
	} else if enclosing != nil {
		result.Symbols = append(result.Symbols, filePath+":"+enclosing.Name)
	}
	if target.lang != "go" {
		files, complete, err := localDependencies(ctx, tx, project, canonical, target, budget)
		if err != nil {
			return result, err
		}
		result.Files = append(result.Files, files...)
		result.Partial = result.Partial || !complete
	} else if len(target.facts.Imports) > 0 {
		module, dir, found, err := moduleFor(ctx, tx, project, canonical, filePath, budget)
		if err != nil {
			return result, err
		}
		if !found {
			result.Partial = true
		} else {
			if len(target.facts.Imports) > 128 {
				result.Partial = true
			} else {
				for _, imp := range target.facts.Imports {
					if imp != module && !strings.HasPrefix(imp, module+"/") {
						result.Partial = true
						continue
					}
					relative := strings.TrimPrefix(strings.TrimPrefix(imp, module), "/")
					if relative != "" && !validPath(relative) {
						result.Partial = true
						continue
					}
					importDir := path.Join(dir, relative)
					if importDir != "." && !validPath(importDir) {
						result.Partial = true
						continue
					}
					importModule, importRoot, found, err := moduleFor(ctx, tx, project, canonical, path.Join(importDir, "_scope.go"), budget)
					if err != nil {
						return result, err
					}
					if !found || importModule != module || importRoot != dir {
						result.Partial = true
						continue
					}
					files, complete, err := importFiles(ctx, tx, project, canonical, importDir, budget)
					if err != nil {
						return result, err
					}
					result.Files = append(result.Files, files...)
					if !complete {
						result.Partial = true
					}
				}
			}
		}
	}
	if err := budget.verify(ctx, canonical); err != nil {
		return result, err
	}

	sort.Strings(result.Files)
	result.Files = compact(result.Files)
	if err := tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}

func moduleFor(ctx context.Context, tx *sql.Tx, project, root, filePath string, budget *readBudget) (string, string, bool, error) {
	dir := path.Dir(filePath)
	for depth := 0; depth < 128; depth++ {
		f, err := lookup(ctx, tx, project, root, path.Join(dir, "go.mod"), budget.parsers)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", "", false, err
		}
		if err == nil {
			_, ok, err := fresh(ctx, root, f, budget)
			if err != nil {
				return "", "", false, err
			}
			if ok && f.lang == "gomod" && !f.facts.Partial && f.facts.Module != "" {
				return f.facts.Module, dir, true, nil
			}
			return "", "", false, nil
		}
		// An unindexed nested module invalidates the enclosing module interpretation.
		if _, ok, err := budget.read(ctx, root, path.Join(dir, "go.mod")); err != nil {
			return "", "", false, err
		} else if ok {
			return "", "", false, nil
		}
		if dir == "." {
			break
		}
		dir = path.Dir(dir)
	}
	return "", "", false, nil
}

func importFiles(ctx context.Context, tx *sql.Tx, project, root, dir string, budget *readBudget) ([]string, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.path,f.content_hash,f.language,f.facts FROM code_files p
 JOIN code_facts f ON f.id=p.fact_id WHERE p.project=$1 AND p.root=$2 AND p.directory=$3
 AND NOT p.deleted AND f.language='go' AND f.parser_version=$4 ORDER BY p.path LIMIT $5`, project, privacy.PathID(root), dir, parserVersion, maxImportFiles+1)
	if err != nil {
		return nil, false, err
	}
	var stored []storedFile
	for rows.Next() {
		var f storedFile
		var data []byte
		if err := rows.Scan(&f.name, &f.hash, &f.lang, &data); err != nil {
			rows.Close()
			return nil, false, err
		}
		if err := json.Unmarshal(data, &f.facts); err != nil {
			rows.Close()
			return nil, false, err
		}
		stored = append(stored, f)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, false, err
	}
	if len(stored) > maxImportFiles {
		return nil, false, nil
	}
	files := []string{}
	complete := len(stored) > 0
	packageName := ""
	for _, f := range stored {
		if strings.HasSuffix(f.name, "_test.go") {
			continue
		}
		_, ok, err := fresh(ctx, root, f, budget)
		if err != nil {
			return nil, false, err
		}
		if !ok || f.facts.Partial {
			complete = false
			continue
		}
		if packageName != "" && f.facts.Package != packageName {
			return nil, false, nil
		}
		packageName = f.facts.Package
		files = append(files, f.name)
	}
	// Hashes alone cannot detect newly added package members.
	entries, err := readDirectory(root, dir)
	if err != nil {
		return nil, false, err
	}
	sort.Strings(entries)
	budget.directories[dir] = entries
	indexed := map[string]bool{}
	for _, f := range stored {
		indexed[f.name] = true
	}
	for _, name := range entries {
		if !indexed[name] {
			complete = false
		}
	}
	if len(files) == 0 {
		complete = false
	}
	return files, complete, nil
}
