package codeindex

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func database(t *testing.T) *sql.DB {
	t.Helper()
	url := os.Getenv("WITHERDB_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("WITHERDB_TEST_DATABASE_URL is not set")
	}
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	admin := stdlib.OpenDB(*config)
	if err := admin.PingContext(context.Background()); err != nil {
		admin.Close()
		t.Fatal("test database connection failed")
	}
	schema := fmt.Sprintf("codeindex_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { db.Close(); _, _ = admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); admin.Close() })
	if err := postgres.Apply(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func write(t *testing.T, root, name, data string) {
	t.Helper()
	target := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Code Index Test", "GIT_AUTHOR_EMAIL=index@example.invalid", "GIT_COMMITTER_NAME=Code Index Test", "GIT_COMMITTER_EMAIL=index@example.invalid")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", args[0], err, output)
	}
	return strings.TrimSpace(string(output))
}

func repositoryFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	write(t, root, "go.mod", "module example.org/project\n\ngo 1.23\n")
	write(t, root, "main.go", "package main\nimport \"example.org/project/dep\"\nfunc Run() { dep.Call() }\n")
	write(t, root, "dep/dep.go", "package dep\nimport \"example.org/project/deep\"\nfunc Call() { deep.End() }\n")
	write(t, root, "deep/deep.go", "package deep\nfunc End() {}\n")
	write(t, root, ".gitignore", "ignored/\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "fixture")
	return root
}

func syncIndex(t *testing.T, db *sql.DB, project, root string) Report {
	t.Helper()
	report, err := Sync(context.Background(), db, project, root)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func resolve(t *testing.T, db *sql.DB, project, root, name string, line, column int) Scope {
	t.Helper()
	scope, err := Resolve(context.Background(), db, project, root, name, line, column)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSyncRebuildsPrivateBase(t *testing.T) {
	db := database(t)
	root := repositoryFixture(t)
	syncIndex(t, db, "p", root)
	if _, err := db.Exec(`UPDATE code_facts SET parser_version='go-ast-v1'`); err != nil {
		t.Fatal(err)
	}
	report := syncIndex(t, db, "p", root)
	if report.Overlays != 0 || report.Parsed != 3 {
		t.Fatalf("unchanged worktree after privacy upgrade: %+v", report)
	}
}

func TestSyncResolveLinkedWorktreesAndFreshness(t *testing.T) {
	db := database(t)
	root := repositoryFixture(t)
	first := syncIndex(t, db, "p", root)
	if first.Parsed != 3 || first.Generation != 1 || first.Overlays != 0 {
		t.Fatalf("first = %+v", first)
	}
	scope := resolve(t, db, "p", root, "main.go", 3, 15)
	if scope.Partial || !reflect.DeepEqual(scope.Files, []string{"dep/dep.go", "main.go"}) || !reflect.DeepEqual(scope.Symbols, []string{"main.go:Run"}) {
		t.Fatalf("scope = %+v", scope)
	}
	again := syncIndex(t, db, "p", root)
	if again.Parsed != 0 || again.Facts != 0 || again.Updated != 0 || again.Generation != 2 {
		t.Fatalf("unchanged = %+v", again)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, root, "worktree", "add", "--detach", linked, "HEAD")
	t.Cleanup(func() { runGit(t, root, "worktree", "remove", "--force", linked) })
	shared := syncIndex(t, db, "p", linked)
	if shared.Parsed != 0 || shared.Facts != 0 {
		t.Fatalf("shared = %+v", shared)
	}
	if got := count(t, db, `SELECT count(*) FROM code_snapshots`); got != 1 {
		t.Fatalf("snapshots = %d", got)
	}
	write(t, linked, "main.go", "package main\nfunc Changed() {}\n")
	stale := resolve(t, db, "p", linked, "main.go", 3, 15)
	if !stale.Partial || len(stale.Symbols) != 0 || !reflect.DeepEqual(stale.Files, []string{"main.go"}) {
		t.Fatalf("stale = %+v", stale)
	}
	original := resolve(t, db, "p", root, "main.go", 3, 15)
	if original.Partial || len(original.Symbols) != 1 {
		t.Fatalf("other worktree changed = %+v", original)
	}
	changed := syncIndex(t, db, "p", linked)
	if changed.Parsed != 1 || changed.Overlays != 1 {
		t.Fatalf("changed = %+v", changed)
	}
	now := resolve(t, db, "p", linked, "main.go", 2, 8)
	if now.Partial || !reflect.DeepEqual(now.Symbols, []string{"main.go:Changed"}) {
		t.Fatalf("updated = %+v", now)
	}
	if _, err := GC(context.Background(), db, time.Now().Add(time.Hour), 1000); err != nil {
		t.Fatal(err)
	}
	original = resolve(t, db, "p", root, "main.go", 3, 15)
	if original.Partial {
		t.Fatalf("GC removed referenced facts: %+v", original)
	}
	syncIndex(t, db, "other-project", root)
	if got := count(t, db, `SELECT count(DISTINCT project) FROM code_facts`); got != 2 {
		t.Fatalf("project isolation = %d", got)
	}
}

func TestRenamesDeletesIgnoredAndUntracked(t *testing.T) {
	db := database(t)
	root := repositoryFixture(t)
	write(t, root, "ignored/hidden.go", "package hidden\nfunc Hidden() {}\n")
	write(t, root, "vendor/hidden.go", "package hidden\n")
	write(t, root, "generated.go", "// Code generated by fixture. DO NOT EDIT.\npackage main\nfunc Hidden() {}\n")
	write(t, root, "new.go", "package main\nfunc New() {}\n")
	first := syncIndex(t, db, "p", root)
	if first.Parsed != 4 {
		t.Fatalf("first = %+v", first)
	}
	if got := count(t, db, `SELECT count(*) FROM code_files WHERE path LIKE 'ignored/%' OR path LIKE 'vendor/%' OR path='generated.go'`); got != 0 {
		t.Fatalf("excluded mappings = %d", got)
	}
	if err := os.Rename(filepath.Join(root, "main.go"), filepath.Join(root, "renamed.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "new.go")); err != nil {
		t.Fatal(err)
	}
	stale := resolve(t, db, "p", root, "main.go", 3, 15)
	if !stale.Partial || len(stale.Symbols) > 0 {
		t.Fatalf("deleted stale = %+v", stale)
	}
	report := syncIndex(t, db, "p", root)
	if report.Parsed != 0 || report.Deleted != 2 {
		t.Fatalf("rename report = %+v", report)
	}
	if got := count(t, db, `SELECT count(*) FROM code_files WHERE path='main.go' AND deleted AND overlay AND fact_id IS NULL`); got != 1 {
		t.Fatal("base deletion did not become a tombstone")
	}
	if got := count(t, db, `SELECT count(*) FROM code_files WHERE path='new.go'`); got != 0 {
		t.Fatal("deleted untracked overlay remains")
	}
	scope := resolve(t, db, "p", root, "renamed.go", 3, 15)
	if scope.Partial || !reflect.DeepEqual(scope.Symbols, []string{"renamed.go:Run"}) {
		t.Fatalf("renamed = %+v", scope)
	}
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-qm", "rename")
	rebased := syncIndex(t, db, "p", root)
	if rebased.Parsed != 0 {
		t.Fatalf("reconciled base = %+v", rebased)
	}
	if got := count(t, db, `SELECT count(*) FROM code_files WHERE path='main.go'`); got != 0 {
		t.Fatal("old base tombstone remains after new base")
	}
}

func TestFallbackAndDirectImportFreshness(t *testing.T) {
	db := database(t)
	root := repositoryFixture(t)
	write(t, root, "ambiguous.go", "package main\nvar First, Second = 1, 2\n")
	write(t, root, "broken.go", "package main\nfunc Broken( {\n")
	write(t, root, "readme.txt", "some text\n")
	syncIndex(t, db, "p", root)
	for _, tc := range []struct {
		name      string
		line, col int
	}{{"ambiguous.go", 2, 10}, {"broken.go", 2, 8}, {"readme.txt", 1, 3}, {"main.go", 3, 999}, {"main.go", 0, 1}} {
		scope := resolve(t, db, "p", root, tc.name, tc.line, tc.col)
		if !scope.Partial || len(scope.Symbols) != 0 || !reflect.DeepEqual(scope.Files, []string{tc.name}) {
			t.Errorf("fallback %s = %+v", tc.name, scope)
		}
	}
	write(t, root, "dep/dep.go", "package dep\nfunc NewCall() {}\n")
	scope := resolve(t, db, "p", root, "main.go", 3, 15)
	if !scope.Partial || !reflect.DeepEqual(scope.Files, []string{"main.go"}) || len(scope.Symbols) != 1 {
		t.Fatalf("stale imported file = %+v", scope)
	}
	syncIndex(t, db, "p", root)
	write(t, root, "go.mod", "module other.org/changed\n")
	scope = resolve(t, db, "p", root, "main.go", 3, 15)
	if !scope.Partial || !reflect.DeepEqual(scope.Files, []string{"main.go"}) {
		t.Fatalf("stale module = %+v", scope)
	}
	if _, err := Resolve(context.Background(), db, "p", root, "../escape.go", 1, 1); err == nil {
		t.Fatal("accepted escaping path")
	}
	unknown := resolve(t, db, "unknown", root, "main.go", 3, 15)
	if !unknown.Partial || len(unknown.Symbols) != 0 {
		t.Fatalf("unknown = %+v", unknown)
	}
}

func TestGitBatchPreservesBinaryAndEmptyBlobs(t *testing.T) {
	db, root := database(t), repositoryFixture(t)
	for name, content := range map[string]string{"a.bin": "a\x00b\n\n", "b": "", "c.bin": "header blob 0\n", "new\nline": "a\x00b\n\n"} {
		write(t, root, name, content)
	}
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "binary")
	if got := syncIndex(t, db, "p", root); got.Overlays != 0 || got.Files != 9 {
		t.Fatal(got)
	}
	if n := count(t, db, "SELECT count(*) FROM code_base_files b JOIN code_facts f ON b.fact_id=f.id WHERE f.content_hash=$1", digest([]byte("a\x00b\n\n"))); n != 2 {
		t.Fatal("binary contents", n)
	}
}

func TestNonGitAndGarbageCollection(t *testing.T) {
	db := database(t)
	root := t.TempDir()
	write(t, root, "p.go", "package p\nfunc Before() {}\n")
	syncIndex(t, db, "p", root)
	write(t, root, "p.go", "package p\nfunc After() {}\n")
	syncIndex(t, db, "p", root)
	n, err := GC(context.Background(), db, time.Now().Add(-time.Hour), 1)
	if err != nil || n != 0 {
		t.Fatalf("young GC = %d,%v", n, err)
	}
	n, err = GC(context.Background(), db, time.Now().Add(time.Hour), 1)
	if err != nil || n != 1 {
		t.Fatalf("orphan GC = %d,%v", n, err)
	}
	scope := resolve(t, db, "p", root, "p.go", 2, 8)
	if scope.Partial || !reflect.DeepEqual(scope.Symbols, []string{"p.go:After"}) {
		t.Fatalf("retained = %+v", scope)
	}
	if _, err := GC(context.Background(), db, time.Now(), 0); err == nil {
		t.Fatal("accepted unbounded GC")
	}
}

func TestConcurrentReconciliationAndGC(t *testing.T) {
	db := database(t)
	root := repositoryFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	results := make(chan Report, 4)
	failures := make(chan error, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			report, err := Sync(ctx, db, "p", root)
			if err != nil {
				failures <- err
			} else {
				results <- report
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := GC(ctx, db, time.Now().Add(time.Hour), 10)
			if err != nil {
				failures <- err
			}
		}()
	}
	wg.Wait()
	close(results)
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	generations := map[int64]bool{}
	parsed := 0
	for report := range results {
		generations[report.Generation] = true
		parsed += report.Parsed
	}
	if n := count(t, db, `SELECT count(*) FROM code_revisions`); n != 1 {
		t.Fatalf("concurrent identical snapshots created %d revisions", n)
	}
	if len(generations) != 4 || parsed != 3 {
		t.Fatalf("generations = %v, parsed = %d", generations, parsed)
	}
	if scope := resolve(t, db, "p", root, "main.go", 3, 15); scope.Partial {
		t.Fatalf("concurrent scope = %+v", scope)
	}
}

func TestFilesystemRaceRollsBackPublication(t *testing.T) {
	for _, change := range []string{"edit", "add", "delete", "checkout"} {
		t.Run(change, func(t *testing.T) {
			db := database(t)
			root := repositoryFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			guard, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer guard.Close()
			var backendPID int64
			if err := guard.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&backendPID); err != nil {
				t.Fatal(err)
			}
			lockID := int64(10000000) + backendPID
			if _, err := guard.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
				t.Fatal(err)
			}
			defer guard.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID)
			if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION code_test_pause() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN PERFORM pg_advisory_xact_lock(%d); RETURN NEW; END $$;
    CREATE TRIGGER code_test_pause BEFORE INSERT ON code_files FOR EACH ROW EXECUTE FUNCTION code_test_pause()`, lockID)); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := Sync(ctx, db, "p", root); done <- err }()
			for {
				var waiting bool
				err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND objid=$1::oid AND NOT granted)`, lockID).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("sync ended before publication barrier: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(5 * time.Millisecond):
				}
			}
			switch change {
			case "edit":
				write(t, root, "main.go", "package main\nfunc Edited() {}\n")
			case "add":
				write(t, root, "new.go", "package main\nfunc Added() {}\n")
			case "delete":
				if err := os.Remove(filepath.Join(root, "main.go")); err != nil {
					t.Fatal(err)
				}
			case "checkout":
				write(t, root, "main.go", "package main\nfunc NewHead() {}\n")
				runGit(t, root, "add", ".")
				runGit(t, root, "commit", "-qm", "new head")
			}
			if _, err := guard.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, lockID); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != ErrChanged {
				t.Fatalf("publication error = %v, want ErrChanged", err)
			}
			for _, table := range []string{"code_worktrees", "code_files", "code_facts", "code_snapshots", "code_revisions"} {
				if n := count(t, db, `SELECT count(*) FROM `+table); n != 0 {
					t.Errorf("%s published %d rows", table, n)
				}
			}
		})
	}
}

func TestGCPreservesReferencedBaseThenReclaimsOldSnapshot(t *testing.T) {
	db := database(t)
	root := repositoryFixture(t)
	syncIndex(t, db, "p", root)
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, root, "worktree", "add", "--detach", linked, "HEAD")
	t.Cleanup(func() { runGit(t, root, "worktree", "remove", "--force", linked) })
	syncIndex(t, db, "p", linked)
	write(t, root, "main.go", "package main\nfunc ChangedBase() {}\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "new base")
	syncIndex(t, db, "p", root)
	if _, err := GC(context.Background(), db, time.Now().Add(time.Hour), 1000); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT count(*) FROM code_snapshots`); n != 2 {
		t.Fatalf("referenced snapshots = %d", n)
	}
	if scope := resolve(t, db, "p", linked, "main.go", 3, 15); scope.Partial {
		t.Fatalf("retained base = %+v", scope)
	}
	runGit(t, linked, "checkout", "--detach", runGit(t, root, "rev-parse", "HEAD"))
	syncIndex(t, db, "p", linked)
	n, err := GC(context.Background(), db, time.Now().Add(time.Hour), 1000)
	if err != nil || n != 1 {
		t.Fatalf("retired base GC = %d,%v", n, err)
	}
	if snapshots := count(t, db, `SELECT count(*) FROM code_snapshots`); snapshots != 1 {
		t.Fatalf("retained snapshots = %d", snapshots)
	}
}

func TestImportMembershipAndNestedModuleFallback(t *testing.T) {
	db := database(t)
	root := repositoryFixture(t)
	syncIndex(t, db, "p", root)
	write(t, root, "dep/new.go", "package dep\nfunc New() {}\n")
	if scope := resolve(t, db, "p", root, "main.go", 3, 15); !scope.Partial {
		t.Fatalf("unindexed import member = %+v", scope)
	}
	syncIndex(t, db, "p", root)
	if scope := resolve(t, db, "p", root, "main.go", 3, 15); scope.Partial || len(scope.Files) != 3 {
		t.Fatalf("indexed import members = %+v", scope)
	}
	write(t, root, "dep/go.mod", "module unrelated.org/module\n")
	if scope := resolve(t, db, "p", root, "main.go", 3, 15); !scope.Partial || len(scope.Files) != 1 {
		t.Fatalf("unindexed nested module = %+v", scope)
	}
	syncIndex(t, db, "p", root)
	if scope := resolve(t, db, "p", root, "main.go", 3, 15); !scope.Partial || len(scope.Files) != 1 {
		t.Fatalf("nested module mismatch = %+v", scope)
	}
}

func TestResolveBudgetFallsBackWithoutParsing(t *testing.T) {
	db := database(t)
	root := repositoryFixture(t)
	var source strings.Builder
	source.WriteString("package dep\n")
	source.WriteString("// " + strings.Repeat("x", 3<<20) + "\n")
	source.WriteString("func Call() {}\n")
	for i := 0; i < 6; i++ {
		write(t, root, fmt.Sprintf("dep/file%d.go", i), source.String())
	}
	syncIndex(t, db, "p", root)
	before := count(t, db, `SELECT count(*) FROM code_facts`)
	scope := resolve(t, db, "p", root, "main.go", 3, 15)
	if !scope.Partial || !reflect.DeepEqual(scope.Files, []string{"main.go"}) || len(scope.Symbols) != 0 {
		t.Fatalf("budget fallback = %+v", scope)
	}
	if after := count(t, db, `SELECT count(*) FROM code_facts`); after != before {
		t.Fatal("resolve wrote facts")
	}
}

func TestDeclarationKeywordsAndDuplicateNames(t *testing.T) {
	db := database(t)
	root := t.TempDir()
	write(t, root, "p.go", "package p\ntype Item struct{}\nvar Single = 1\nfunc init() {}\nfunc init() {}\n")
	syncIndex(t, db, "p", root)
	for _, tc := range []struct {
		line   int
		symbol string
	}{{2, "p.go:Item"}, {3, "p.go:Single"}} {
		scope := resolve(t, db, "p", root, "p.go", tc.line, 1)
		if scope.Partial || !reflect.DeepEqual(scope.Symbols, []string{tc.symbol}) {
			t.Errorf("declaration keyword at %d = %+v", tc.line, scope)
		}
	}
	for _, line := range []int{4, 5} {
		scope := resolve(t, db, "p", root, "p.go", line, 7)
		if !scope.Partial || len(scope.Symbols) != 0 {
			t.Errorf("ambiguous init at %d = %+v", line, scope)
		}
	}
}

func TestRepositoryDiscoveryIgnoresGitEnvironmentOverrides(t *testing.T) {
	root := repositoryFixture(t)
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "missing.git"))
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	repo, err := discover(context.Background(), root)
	if err != nil || !repo.git || repo.commit == "" {
		t.Fatalf("repository discovery = %+v, %v", repo, err)
	}
}
