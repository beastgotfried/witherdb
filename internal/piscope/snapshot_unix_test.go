//go:build darwin || linux

package piscope

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSnapshotExtendedAttributes(t *testing.T) {
	root := worktree(t)
	put(t, root, "input", "same bytes")
	file := filepath.Join(root, "input")
	name := "user.piscope_fixture"
	if runtime.GOOS == "darwin" {
		name = "com.piscope.fixture"
	}
	before := take(t, root, ".")
	if err := unix.Setxattr(file, name, []byte("synthetic metadata"), 0); err != nil {
		t.Fatal(err)
	}
	added := take(t, root, ".")
	if added == before {
		t.Fatal("extended attribute was omitted")
	}
	if err := unix.Setxattr(file, name, []byte("synthetic changed metadata"), 0); err != nil {
		t.Fatal(err)
	}
	if take(t, root, ".") == added {
		t.Fatal("extended attribute edit was omitted")
	}
	if err := unix.Removexattr(file, name); err != nil {
		t.Fatal(err)
	}
	if take(t, root, ".") != before {
		t.Fatal("restoring extended attributes did not restore identity")
	}
}

func TestSnapshotSpecialFilesAreUnknown(t *testing.T) {
	root := worktree(t)
	if err := unix.Mkfifo(filepath.Join(root, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := Snapshot(context.Background(), root, "."); got != "" || err == nil {
		t.Fatalf("special file produced evidence: %q, %v", got, err)
	}
}

func TestSnapshotSymlinkReplacementRace(t *testing.T) {
	root, staging := worktree(t), worktree(t)
	put(t, root, "input", "local bytes")
	put(t, staging, "external", "synthetic private bytes that must never be read")
	want := take(t, root, ".")
	stop, ready := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	var writeErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		close(ready)
		for {
			select {
			case <-stop:
				return
			default:
			}
			// Stage outside root, so a successful snapshot has only one possible
			// local state. Rename atomically replaces a regular file with a
			// symlink and back; no external executable or shell is involved.
			regular, link := filepath.Join(staging, "regular"), filepath.Join(staging, "link")
			if writeErr = os.WriteFile(regular, []byte("local bytes"), 0600); writeErr != nil {
				return
			}
			if writeErr = os.Rename(regular, filepath.Join(root, "input")); writeErr != nil {
				return
			}
			if writeErr = os.Symlink(filepath.Join(staging, "external"), link); writeErr != nil {
				return
			}
			if writeErr = os.Rename(link, filepath.Join(root, "input")); writeErr != nil {
				return
			}
		}
	}()
	<-ready
	for i := 0; i < 50; i++ {
		got, err := Snapshot(context.Background(), root, ".")
		if err == nil && got != want {
			t.Errorf("replacement race supplied evidence of a symlink target: %q", got)
			break
		}
		if err != nil && got != "" {
			t.Error("failed snapshot returned partial evidence")
			break
		}
	}
	close(stop)
	wg.Wait()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
}

func TestSnapshotConcurrentContentChanges(t *testing.T) {
	root := worktree(t)
	a, b := strings.Repeat("a", 128<<10), strings.Repeat("b", 128<<10)
	put(t, root, "input", a)
	wantA := take(t, root, ".")
	put(t, root, "input", b)
	wantB := take(t, root, ".")
	f, err := os.OpenFile(filepath.Join(root, "input"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var writeErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		data := [][]byte{[]byte(a), []byte(b)}
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, writeErr = f.WriteAt(data[i%2], 0); writeErr != nil {
				return
			}
		}
	}()
	for i := 0; i < 25; i++ {
		got, err := Snapshot(context.Background(), root, ".")
		if err == nil && got != wantA && got != wantB {
			t.Errorf("concurrent write certified inconsistent content: %q", got)
			break
		}
	}
	close(stop)
	wg.Wait()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
}
