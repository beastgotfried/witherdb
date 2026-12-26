package codeindex

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

func TestIndexHistoryTracksUncommittedContent(t *testing.T) {
	db, root := database(t), repositoryFixture(t)
	ctx := context.Background()
	history := func(dir string, n int) []Revision {
		t.Helper()
		rows, err := History(ctx, db, "p", dir, n)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	syncIndex(t, db, "p", root)
	syncIndex(t, db, "p", root)
	if got := history(root, 10); len(got) != 1 || got[0].Added != 5 || got[0].Generation != 1 {
		t.Fatal(got)
	}
	linked := filepath.Join(t.TempDir(), "other")
	runGit(t, root, "worktree", "add", "--detach", linked, "HEAD")
	t.Cleanup(func() { runGit(t, root, "worktree", "remove", "--force", linked) })
	syncIndex(t, db, "p", linked)
	write(t, root, "main.go", "package main\nfunc Edited() {}\n")
	runGit(t, root, "add", "main.go")
	write(t, root, "new.py", "def work(): return 42\n")
	if err := os.Remove(filepath.Join(root, "dep/dep.go")); err != nil {
		t.Fatal(err)
	}
	syncIndex(t, db, "p", root)
	write(t, root, "main.go", "package main\nfunc Later() {}\n")
	syncIndex(t, db, "p", root)
	if _, err := GC(ctx, db, time.Now().Add(time.Hour), 100); err != nil {
		t.Fatal(err)
	}
	rows := history(root, 2)
	if len(rows) != 2 || rows[0].Generation != 4 || rows[1].Generation != 3 || rows[1].Added != 1 || rows[1].Modified != 1 || rows[1].Removed != 1 {
		t.Fatal(rows)
	}
	if len(rows[0].Changes) != 1 || len(rows[1].Changes) != 3 {
		t.Fatal(rows)
	}
	change := rows[0].Changes[0]
	if change.PathID != privacy.PathID("main.go") || change.Before != rows[1].Changes[1].After || change.After != digest([]byte("package main\nfunc Later() {}\n")) || change.Before == change.After {
		t.Fatal(rows)
	}
	if got := history(linked, 10); len(got) != 1 || got[0].Generation != 1 {
		t.Fatal("sibling leak", got)
	}
	if _, err := History(ctx, db, "p", root, 0); err == nil {
		t.Fatal("accepted invalid limit")
	}
}

func TestHistoryUpgradeWithUnchangedOverlay(t *testing.T) {
	db, root := database(t), t.TempDir()
	write(t, root, "index.go", "package index\n")
	syncIndex(t, db, "p", root)
	if _, err := db.Exec("DELETE FROM code_revisions"); err != nil {
		t.Fatal(err)
	}
	syncIndex(t, db, "p", root)
	rows, err := History(context.Background(), db, "p", root, 1)
	if err != nil || len(rows) != 1 || rows[0].Generation != 2 || len(rows[0].Changes) != 0 {
		t.Fatal(rows, err)
	}
}

func TestHistoryRetention(t *testing.T) {
	db, root := database(t), t.TempDir()
	syncIndex(t, db, "p", root)
	if _, err := db.Exec(`INSERT INTO code_revisions(project,root,generation,base_commit,partial,added,modified,removed,changes)
 SELECT project,root,n,'',false,0,0,0,'[]' FROM code_worktrees CROSS JOIN generate_series(2,100) n;
 UPDATE code_worktrees SET generation=100`); err != nil {
		t.Fatal(err)
	}
	write(t, root, "a", "new")
	syncIndex(t, db, "p", root)
	rows, err := History(context.Background(), db, "p", root, 100)
	if err != nil || len(rows) != 100 || rows[0].Generation != 101 || rows[99].Generation != 2 || count(t, db, "SELECT count(*) FROM code_revisions") != 100 {
		t.Fatal("retention", err)
	}
}

func TestIndexHistoryBounded(t *testing.T) {
	db, root := database(t), t.TempDir()
	for i := 0; i < 70; i++ {
		write(t, root, string(rune('一'+i))+".txt", "content")
	}
	syncIndex(t, db, "p", root)
	rows, err := History(context.Background(), db, "p", root, 1)
	if err != nil || len(rows) != 1 || rows[0].Added != 70 || !rows[0].Truncated || len(rows[0].Changes) != 64 {
		t.Fatal(rows, err)
	}
}
