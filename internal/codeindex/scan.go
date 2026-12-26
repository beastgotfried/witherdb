package codeindex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

const (
	maxFileBytes = 4 << 20
	maxScanBytes = 256 << 20
	maxFiles     = 100000
)

// ErrChanged means reconciliation observed a filesystem or Git snapshot change.
var ErrChanged = errors.New("code index: worktree changed during synchronization")

// ErrBudget means the complete reconciliation exceeded its file or byte limit.
var ErrBudget = errors.New("code index: reconciliation budget exceeded")

type repository struct {
	root, identity, commit string
	git                    bool
}
type source struct {
	hash string
	data []byte
}

func canonicalRoot(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("code index: root is not a directory")
	}
	return abs, nil
}

func discover(ctx context.Context, root string) (repository, error) {
	canonical, err := canonicalRoot(root)
	if err != nil {
		return repository{}, err
	}
	r := repository{root: canonical, identity: canonical}
	top, err := git(ctx, canonical, "rev-parse", "--show-toplevel")
	if err != nil {
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		for current := canonical; ; current = filepath.Dir(current) {
			if _, statErr := os.Lstat(filepath.Join(current, ".git")); statErr == nil {
				return r, err
			} else if !os.IsNotExist(statErr) {
				return r, statErr
			}
			if parent := filepath.Dir(current); parent == current {
				break
			}
		}
		return r, nil
	}
	gitRoot, err := canonicalRoot(strings.TrimSpace(string(top)))
	if err != nil {
		return r, err
	}
	if gitRoot != canonical {
		return r, errors.New("code index: root must be the git worktree root")
	}
	common, err := git(ctx, canonical, "rev-parse", "--git-common-dir")
	if err != nil {
		return r, err
	}
	commonPath := strings.TrimSpace(string(common))
	if !filepath.IsAbs(commonPath) {
		commonPath = filepath.Join(canonical, commonPath)
	}
	r.identity, err = filepath.EvalSymlinks(commonPath)
	if err != nil {
		return r, err
	}
	r.git = true
	head, err := git(ctx, canonical, "rev-parse", "--verify", "HEAD")
	if err == nil {
		r.commit = strings.TrimSpace(string(head))
		return r, nil
	}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	// An unborn branch has files but no immutable base yet.
	_, err = git(ctx, canonical, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return r, errors.New("code index: cannot determine git HEAD")
	}
	return r, nil
}

func git(ctx context.Context, root string, args ...string) ([]byte, error) {
	return gitInput(ctx, root, nil, args...)
}

func gitInput(ctx context.Context, root string, input io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-C", root}, args...)...)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_OPTIONAL_LOCKS", "GIT_NO_REPLACE_OBJECTS":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_NO_REPLACE_OBJECTS=1")
	cmd.Stdin = input
	cmd.Stderr = io.Discard
	// Output is bounded even when a repository contains unexpectedly many paths.
	output := &boundedBuffer{remaining: maxScanBytes}
	cmd.Stdout = output
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("code index: git %s failed: %w", args[0], err)
	}
	return output.data, nil
}

type boundedBuffer struct {
	data      []byte
	remaining int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.remaining {
		return 0, ErrBudget
	}
	b.data = append(b.data, p...)
	b.remaining -= len(p)
	return len(p), nil
}

func ignored(name string) bool {
	if privacy.Mask(name) != name {
		return true
	}
	for _, component := range strings.Split(name, "/") {
		switch component {
		case ".git", "vendor", "node_modules", "build", "dist", "target", ".next", ".yarn", ".pnpm-store", ".venv", "venv", "__pycache__", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".tox", ".nox":
			return true
		}
	}
	return false
}

func validPath(name string) bool {
	return name != "" && name != "." && !strings.ContainsAny(name, "\x00\\:") && utf8.ValidString(name) && !strings.HasPrefix(name, "/") && path.Clean(name) == name && name != ".." && !strings.HasPrefix(name, "../")
}

func candidates(ctx context.Context, r repository) ([]string, error) {
	var paths []string
	if r.git {
		data, err := git(ctx, r.root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
		if err != nil {
			return nil, err
		}
		for _, name := range strings.Split(string(data), "\x00") {
			if validPath(name) && !ignored(name) {
				paths = append(paths, name)
			}
		}
	} else {
		err := filepath.WalkDir(r.root, func(full string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if full == r.root {
				return nil
			}
			name, err := filepath.Rel(r.root, full)
			if err != nil {
				return err
			}
			name = filepath.ToSlash(name)
			if ignored(name) {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.IsDir() && validPath(name) {
				paths = append(paths, name)
			}
			if len(paths) > maxFiles {
				return ErrBudget
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(paths)
	paths = compact(paths)
	if len(paths) > maxFiles {
		return nil, ErrBudget
	}
	return paths, nil
}

func compact(values []string) []string {
	out := values[:0]
	for _, s := range values {
		if len(out) == 0 || out[len(out)-1] != s {
			out = append(out, s)
		}
	}
	return out
}

func readSource(root, name string) ([]byte, bool, error) {
	return readSourceLimit(root, name, maxFileBytes)
}

func readSourceLimit(root, name string, limit int) ([]byte, bool, error) {
	if !validPath(name) || ignored(name) {
		return nil, false, nil
	}
	f, err := openWithin(root, name, false)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		return nil, false, nil
	}
	if info.Size() > int64(limit) {
		return nil, false, ErrBudget
	}
	readLimit := limit
	if readLimit > maxFileBytes {
		readLimit = maxFileBytes
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(readLimit)+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxFileBytes {
		return nil, false, nil
	}
	if len(data) > limit {
		return nil, false, ErrBudget
	}
	if language(name) == "go" && generated(data) {
		return nil, false, nil
	}
	return data, true, nil
}

func scan(ctx context.Context, r repository) (map[string]source, int, error) {
	names, err := candidates(ctx, r)
	if err != nil {
		return nil, 0, err
	}
	files := make(map[string]source, len(names))
	total, skipped := 0, 0
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, skipped, err
		}
		data, ok, err := readSource(r.root, name)
		if err != nil {
			return nil, skipped, err
		}
		if !ok {
			skipped++
			continue
		}
		total += len(data)
		if total > maxScanBytes {
			return nil, skipped, ErrBudget
		}
		files[name] = source{hash: digest(data), data: data}
	}
	return files, skipped, nil
}

func readDirectory(root, dir string) ([]string, error) {
	if dir != "." && !validPath(dir) {
		return nil, errors.New("code index: invalid import directory")
	}
	f, err := openWithin(root, dir, true)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(maxImportFiles + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > maxImportFiles {
		return nil, ErrBudget
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		names = append(names, path.Join(dir, entry.Name()))
	}
	return names, nil
}
