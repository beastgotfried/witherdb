package gate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"unicode/utf8"

	"github.com/beastgotfried/witherdb/internal/hooks"
)

func TestGateAcrossWorktrees(t *testing.T) {
	ctx := context.Background()
	a, b := t.TempDir(), t.TempDir()
	write := func(dir, path, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{a, b} {
		write(dir, "x.go", "one")
		write(dir, "go.mod", "first")
	}
	files, err := Snapshot(ctx, a, []string{"x.go", "go.mod"})
	if err != nil {
		t.Fatal(err)
	}
	receipt := Receipt{ID: "id", Files: files, Primary: "x.go", Evidence: "E12"}
	check := func(root, reason string, want hooks.Decision) {
		t.Helper()
		if got := Decide(ctx, root, receipt, reason); got.Decision != want {
			t.Fatalf("want %q got %v", want, got)
		}
	}
	check(a, "  ", hooks.HardBlock)
	check(a, "recheck", hooks.Allow)
	check(a, "", hooks.HardBlock)
	write(b, "go.mod", "after")
	check(b, "", hooks.SoftWarn)
	write(b, "x.go", "two")
	check(b, "", hooks.Allow)
	check(a, "", hooks.HardBlock)
	receipt.Files = nil
	check(a, "", hooks.SoftWarn)
	if _, err := Snapshot(ctx, a, []string{filepath.Join(b, "x.go")}); err == nil {
		t.Fatal("accepted sibling worktree")
	}
	if err := os.Symlink(filepath.Join(b, "x.go"), filepath.Join(a, "link")); err == nil {
		if _, err := Snapshot(ctx, a, []string{"link"}); err == nil {
			t.Fatal("accepted symlink outside worktree")
		}
	}
}

func TestExactActionAndRedaction(t *testing.T) {
	if Fingerprint("CMD", ".", `test 'a b'`) == Fingerprint("CMD", ".", `test 'a  b'`) {
		t.Fatal("quoted spaces collapsed")
	}
	if Redact("Authorization: Bearer abc", 10) != "[redacted]" || !utf8.ValidString(Redact("élan", 1)) {
		t.Fatal("unsafe excerpt")
	}
	if ErrorSignature("/tmp/a.go:1:2 invalid type") != ErrorSignature("/work/b.go:19:7 invalid type") {
		t.Fatal("source positions affect signature")
	}
}
