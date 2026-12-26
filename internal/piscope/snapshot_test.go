//go:build darwin || linux

package piscope

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func worktree(t *testing.T) string {
	t.Helper()
	// macOS's system temporary directory has a symlink ancestor. Snapshot
	// deliberately requires a physical root, so resolve the test fixture once.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func put(t *testing.T, root, name, contents string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func take(t *testing.T, root, dir string) string {
	t.Helper()
	s, err := Snapshot(context.Background(), root, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(s) {
		t.Fatalf("invalid digest: %q", s)
	}
	return s
}

func TestSnapshotDependencyDataChanges(t *testing.T) {
	root := worktree(t)
	put(t, root, "test_total.py", "assert int(open('dependency.txt').read()) == 42\n")
	put(t, root, "conftest.py", "# synthetic fixture\n")
	put(t, root, "dependency.txt", "41\n")
	want := take(t, root, ".")
	info, err := os.Stat(filepath.Join(root, "dependency.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if take(t, root, ".") != want {
		t.Fatal("unchanged state changed digest")
	}
	put(t, root, "dependency.txt", "42\n")
	// Identical filename, size and mtime still cannot stand in for file bytes.
	if err := os.Chtimes(filepath.Join(root, "dependency.txt"), info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if take(t, root, ".") == want {
		t.Fatal("data edit with unchanged test filename was missed")
	}
	put(t, root, "dependency.txt", "41\n")
	if take(t, root, ".") != want {
		t.Fatal("restoring bytes did not restore state identity")
	}
}

func TestSnapshotAllLocalInputs(t *testing.T) {
	for _, name := range []string{
		"untracked.txt", ".env", ".hidden/config", "pytest.ini", "conftest.py", "dependency.txt",
		"go.mod", "go.sum", ".gitignore", "data/input.bin", "__pycache__/test.cpython.pyc", ".pytest_cache/v/cache/lastfailed",
		"node_modules/local/data", "vendor/local/data", "nested/.git/config",
	} {
		t.Run(name, func(t *testing.T) {
			root := worktree(t)
			put(t, root, name, "before")
			old := take(t, root, ".")
			put(t, root, name, "after!")
			if take(t, root, ".") == old {
				t.Fatal("local input content was omitted")
			}
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(name))); err != nil {
				t.Fatal(err)
			}
			if take(t, root, ".") == old {
				t.Fatal("deletion was omitted")
			}
		})
	}
}

func TestSnapshotNamesPermissionsAndDirectories(t *testing.T) {
	root := worktree(t)
	put(t, root, "a", "same")
	first := take(t, root, ".")
	if err := os.Rename(filepath.Join(root, "a"), filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	second := take(t, root, ".")
	if first == second {
		t.Fatal("rename was omitted")
	}
	if err := os.Chmod(filepath.Join(root, "b"), 0700); err != nil {
		t.Fatal(err)
	}
	third := take(t, root, ".")
	if second == third {
		t.Fatal("mode change was omitted")
	}
	if err := os.Mkdir(filepath.Join(root, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	fourth := take(t, root, ".")
	if third == fourth {
		t.Fatal("empty directory was omitted")
	}
	if err := os.Chmod(filepath.Join(root, "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	if take(t, root, ".") == fourth {
		t.Fatal("directory mode was omitted")
	}
}

func TestSnapshotCreationOrderAndTimestamps(t *testing.T) {
	a, b := worktree(t), worktree(t)
	put(t, a, "one/data", "1")
	put(t, a, "two/data", "2")
	put(t, b, "two/data", "2")
	put(t, b, "one/data", "1")
	when := time.Unix(100, 0)
	if err := os.Chtimes(filepath.Join(b, "one/data"), when, when); err != nil {
		t.Fatal(err)
	}
	if take(t, a, ".") != take(t, b, ".") {
		t.Fatal("state identity depends on creation order, root location or timestamps")
	}
}

func TestSnapshotSubdirectoryStillIncludesSiblings(t *testing.T) {
	root := worktree(t)
	put(t, root, "tests/test_total.py", "# fixture")
	put(t, root, "data/dependency.txt", "41")
	want := take(t, root, "tests")
	if want != take(t, root, ".") {
		t.Fatal("working directory narrowed local state")
	}
	put(t, root, "data/dependency.txt", "42")
	if take(t, root, "tests") == want {
		t.Fatal("sibling data was omitted")
	}
}

func TestSnapshotOnlyRootGitIsExcluded(t *testing.T) {
	for _, gitfile := range []bool{false, true} {
		t.Run(map[bool]string{false: "directory", true: "file"}[gitfile], func(t *testing.T) {
			root := worktree(t)
			name := ".git/config"
			if gitfile {
				name = ".git"
			}
			put(t, root, name, "synthetic metadata")
			want := take(t, root, ".")
			put(t, root, name, "changed synthetic metadata")
			if take(t, root, ".") != want {
				t.Fatal("root git metadata affected digest")
			}
		})
	}
}

func TestSnapshotInvalidRootsAndDirectories(t *testing.T) {
	root := worktree(t)
	put(t, root, "file", "data")
	for _, tt := range []struct{ root, dir string }{
		{".", "."}, {root, ""}, {root, "../escape"}, {root, root}, {root, "missing"}, {root, "file"},
		{root, "x/../."}, {root, ".git"}, {root, "bad\x00dir"}, {root + "/child/..", "."},
	} {
		got, err := Snapshot(context.Background(), tt.root, tt.dir)
		if got != "" || err == nil {
			t.Errorf("unexpected evidence for invalid root/dir: %q %v", got, err)
		}
	}
}

func TestSnapshotSymlinksAreUnknown(t *testing.T) {
	for _, target := range []string{"outside", "inside", "directory", "broken", "root", "ancestor", ".git"} {
		t.Run(target, func(t *testing.T) {
			root, external := worktree(t), worktree(t)
			put(t, root, "local", "local")
			put(t, external, "synthetic-private-name", "synthetic-private-contents")
			link, dest := filepath.Join(root, "link"), filepath.Join(external, "synthetic-private-name")
			switch target {
			case "inside":
				dest = filepath.Join(root, "local")
			case "directory":
				dest = external
			case "broken":
				dest = filepath.Join(external, "absent")
			case ".git":
				link = filepath.Join(root, ".git")
			case "root", "ancestor":
				link, dest = filepath.Join(external, "link"), root
			}
			if err := os.Symlink(dest, link); err != nil {
				t.Fatal(err)
			}
			if target == "root" {
				root = link
			} else if target == "ancestor" {
				if err := os.Mkdir(filepath.Join(root, "sub"), 0700); err != nil {
					t.Fatal(err)
				}
				root = filepath.Join(link, "sub")
			}
			got, err := Snapshot(context.Background(), root, ".")
			if got != "" || err == nil {
				t.Fatal("symlink provided execution-state evidence")
			}
			if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "synthetic-private") {
				t.Fatalf("error disclosed fixture path or data: %v", err)
			}
		})
	}
}

func TestSnapshotBudgets(t *testing.T) {
	for _, test := range []struct {
		name   string
		budget limits
	}{
		{"entries", limits{entries: 2, depth: 32, file: 1024, total: 1024, duration: time.Second}},
		{"depth", limits{entries: 100, depth: 1, file: 1024, total: 1024, duration: time.Second}},
		{"file", limits{entries: 100, depth: 32, file: 3, total: 1024, duration: time.Second}},
		{"total", limits{entries: 100, depth: 32, file: 1024, total: 7, duration: time.Second}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := worktree(t)
			put(t, root, "a/b", "1234")
			put(t, root, "c", "5678")
			got, err := snapshot(context.Background(), root, ".", test.budget)
			if got != "" || !errors.Is(err, ErrBudget) {
				t.Fatalf("budget produced evidence: %q, %v", got, err)
			}
		})
	}
	root := worktree(t)
	f, err := os.Create(filepath.Join(root, "large"))
	if err != nil {
		t.Fatal(err)
	}
	err = f.Truncate(snapshotLimits.file + 1)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Snapshot(context.Background(), root, "."); got != "" || !errors.Is(err, ErrBudget) {
		t.Fatalf("oversized file produced evidence: %q, %v", got, err)
	}
}

func TestSnapshotCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := Snapshot(ctx, worktree(t), "."); got != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled snapshot: %q, %v", got, err)
	}
	budget := snapshotLimits
	budget.duration = -time.Second
	if got, err := snapshot(context.Background(), worktree(t), ".", budget); got != "" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired snapshot: %q, %v", got, err)
	}
}
