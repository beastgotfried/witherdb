package codeindex

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"strings"
	"unicode"
)

// dependencyResolver observes absent higher-priority candidates too. A new
// module, stub, or index file invalidates the result even before the next Sync.
type dependencyResolver struct {
	ctx           context.Context
	tx            *sql.Tx
	project, root string
	budget        *readBudget
	files         []string
	complete      bool
	observed      map[string]bool
}

func (r *dependencyResolver) candidate(name string) (bool, error) {
	if !validPath(name) || ignored(name) {
		return false, nil
	}
	if present, ok := r.observed[name]; ok {
		return present, nil
	}
	data, present, err := r.budget.read(r.ctx, r.root, name)
	if err == nil {
		r.observed[name] = present
	}
	if err != nil || !present {
		return false, err
	}
	f, err := lookup(r.ctx, r.tx, r.project, r.root, name, r.budget.parsers)
	if errors.Is(err, sql.ErrNoRows) {
		r.complete = false
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if f.hash != digest(data) || f.facts.Partial || f.lang != language(name) {
		r.complete = false
		return true, nil
	}
	r.files = append(r.files, name)
	return true, nil
}

func localDependencies(ctx context.Context, tx *sql.Tx, project, root string, target storedFile, budget *readBudget) ([]string, bool, error) {
	r := &dependencyResolver{ctx: ctx, tx: tx, project: project, root: root, budget: budget, complete: true, observed: map[string]bool{}}
	if target.lang == "typescript" {
		for i, imp := range target.facts.Imports {
			if i >= 128 {
				r.complete = false
				break
			}
			if !strings.HasPrefix(imp, "./") && !strings.HasPrefix(imp, "../") {
				// Package aliases, tsconfig paths and external dependencies are not
				// guessed from config files or executed through module resolution.
				r.complete = false
				continue
			}
			base := path.Clean(path.Join(path.Dir(target.name), imp))
			if base != "." && !validPath(base) {
				r.complete = false
				continue
			}
			directory := strings.HasSuffix(imp, "/") || path.Base(imp) == "." || path.Base(imp) == ".."
			found, err := r.typescript(base, directory)
			if err != nil {
				return nil, false, err
			}
			if !found {
				r.complete = false
			}
		}
	} else {
		for i, dep := range target.facts.Dependencies {
			if i >= 128 {
				r.complete = false
				break
			}
			if err := r.python(target.name, dep); err != nil {
				return nil, false, err
			}
		}
	}
	return r.files, r.complete, nil
}

func (r *dependencyResolver) typescript(base string, directory bool) (bool, error) {
	// TypeScript's extension substitution also applies to .js specifiers in
	// Node-style imports. No package.json or filesystem outside root is read.
	if directory {
		for _, name := range []string{"index.ts", "index.tsx", "index.d.ts"} {
			found, err := r.candidate(path.Join(base, name))
			if err != nil || found {
				return found, err
			}
		}
		return false, nil
	}
	ext := path.Ext(base)
	if ext == ".js" || ext == ".jsx" {
		base = strings.TrimSuffix(base, ext)
	}
	if strings.HasSuffix(base, ".ts") || strings.HasSuffix(base, ".tsx") {
		return r.candidate(base)
	}
	for _, suffix := range []string{".ts", ".tsx", ".d.ts", "/index.ts", "/index.tsx", "/index.d.ts"} {
		found, err := r.candidate(base + suffix)
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

func pythonModule(value string) bool {
	if value == "" {
		return true
	}
	for _, component := range strings.Split(value, ".") {
		if component == "" {
			return false
		}
		for i, c := range component {
			if c != '_' && !unicode.IsLetter(c) && (i == 0 || !unicode.IsDigit(c)) {
				return false
			}
		}
	}
	return true
}

func (r *dependencyResolver) python(target string, dep dependency) error {
	level := len(dep.Module) - len(strings.TrimLeft(dep.Module, "."))
	module := strings.TrimLeft(dep.Module, ".")
	if !pythonModule(module) {
		r.complete = false
		return nil
	}
	var roots []string
	if level > 0 {
		dir := path.Dir(target)
		for n := 1; n < level; n++ {
			if dir == "." {
				r.complete = false
				return nil
			}
			dir = path.Dir(dir)
		}
		roots = []string{dir}
	} else {
		// Conventional repository and src layouts, plus script-local imports.
		// Ancestors cover a nested Python package without running setup.py.
		roots = []string{".", "src"}
		for dir, depth := path.Dir(target), 0; dir != "." && depth < 32; dir, depth = path.Dir(dir), depth+1 {
			roots = append(roots, dir)
		}
	}
	// The index cannot know which sys.path an agent will use. Keep an
	// absolute import only when exactly one candidate root resolves it.
	start := len(r.files)
	matches := 0
	seen := map[string]bool{}
	for _, root := range roots {
		if seen[root] {
			continue
		}
		seen[root] = true
		base := path.Join(root, strings.ReplaceAll(module, ".", "/"))
		if base != "." && !validPath(base) {
			r.complete = false
			continue
		}
		found, err := r.pythonFile(base)
		if err != nil {
			return err
		}
		// from package import submodule may resolve through a namespace package.
		childFound := false
		for _, name := range dep.Names {
			if name == "*" || !pythonModule(name) {
				continue
			}
			ok, err := r.pythonFile(path.Join(base, strings.ReplaceAll(name, ".", "/")))
			if err != nil {
				return err
			}
			childFound = childFound || ok
		}
		if found || childFound {
			// Package initializers are execution/import dependencies as well.
			if level > 0 {
				if _, err := r.pythonInit(root); err != nil {
					return err
				}
			}
			for dir := path.Dir(base); dir != "." && dir != root; dir = path.Dir(dir) {
				if _, err := r.pythonInit(dir); err != nil {
					return err
				}
			}
			matches++
		}
	}
	if matches != 1 {
		r.complete = false
		r.files = r.files[:start]
	}
	return nil
}

func (r *dependencyResolver) pythonInit(base string) (bool, error) {
	for _, suffix := range []string{"/__init__.py", "/__init__.pyi"} {
		found, err := r.candidate(path.Join(base, strings.TrimPrefix(suffix, "/")))
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

func (r *dependencyResolver) pythonFile(base string) (bool, error) {
	if found, err := r.pythonInit(base); found || err != nil {
		return found, err
	}
	if base != "." {
		for _, suffix := range []string{".py", ".pyi"} {
			found, err := r.candidate(base + suffix)
			if err != nil || found {
				return found, err
			}
		}
	}
	return false, nil
}
