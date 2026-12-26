package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/postgres"
	"github.com/beastgotfried/witherdb/internal/privacy"
)

type Project struct {
	ID     string `json:"project"`
	Root   string `json:"root"`
	Repo   string `json:"repository"`
	Dir    string `json:"directory"`
	Branch string `json:"branch"`
}

func Locate(ctx context.Context, cwd, branch string) (Project, error) {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return Project{}, err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return Project{}, err
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return Project{}, errors.New("invalid worktree directory")
	}
	root := abs
	for {
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
			break
		}
		if _, err := os.Stat(filepath.Join(root, ".witherdb", "config.json")); err == nil {
			break
		}
		next := filepath.Dir(root)
		if next == root {
			root = abs
			break
		}
		root = next
	}
	repo := root
	if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
		git := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir")
		for _, v := range os.Environ() {
			if !strings.HasPrefix(v, "GIT_") {
				git.Env = append(git.Env, v)
			}
		}
		out, err := git.Output()
		if err != nil {
			return Project{}, errors.New("cannot identify Git worktree")
		}
		repo, err = filepath.EvalSymlinks(strings.TrimSpace(string(out)))
		if err != nil {
			return Project{}, errors.New("invalid Git directory")
		}
	}
	dir, err := gate.Relative(root, abs)
	if err != nil {
		return Project{}, err
	}
	if branch == "" {
		branch = "main"
	}
	return Project{ID: gate.Digest([]byte(repo)), Root: root, Repo: repo, Dir: dir, Branch: branch}, nil
}

func (p Project) worktreeID() string { return privacy.PathID(p.Root) }

func (p Project) Register(ctx context.Context, db *sql.DB) error {
	return (postgres.Store{DB: db}).Register(ctx, p.ID, p.Repo, p.Root)
}

func (p Project) Validate(ctx context.Context, db *sql.DB) error {
	var found bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worktrees w JOIN projects p ON p.id=w.project_id WHERE p.id=$1 AND w.path=$2 AND p.repository_path=$3)`, p.ID, p.worktreeID(), privacy.PathID(p.Repo)).Scan(&found); err != nil {
		return err
	}
	if !found {
		return errors.New("unregistered worktree: run witherdb project add .")
	}
	return nil
}
