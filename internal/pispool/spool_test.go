package pispool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func record(id int) Record {
	exit := 1
	return Record{ProjectID: strings.Repeat("a", 64), WorktreeID: "path:" + strings.Repeat("b", 64), Branch: "run-" + strings.Repeat("c", 32), EventID: fmt.Sprintf("%064x", id), Fingerprint: strings.Repeat("d", 64), Kind: "CMD", Tool: "test", Summary: "test failed", Evidence: "assertion mismatch", Failed: true, ExitCode: &exit, OccurredAt: time.Unix(1700000000, 0)}
}

func queueDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "runtime")
	return dir
}

func enqueue(t *testing.T, dir string, id int) {
	t.Helper()
	if err := Enqueue(context.Background(), dir, record(id)); err != nil {
		t.Fatal(err)
	}
}

func TestRestartDuplicateConflictAndReplay(t *testing.T) {
	ctx := context.Background()
	dir := queueDir(t)
	enqueue(t, dir, 1)
	enqueue(t, dir, 1)
	conflict := record(1)
	conflict.Summary = "different result"
	if err := Enqueue(ctx, dir, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict: %v", err)
	}
	failure := errors.New("delivery unavailable")
	if n, err := Drain(ctx, dir, 1, func(context.Context, Record) error { return failure }); n != 0 || !errors.Is(err, failure) {
		t.Fatalf("failed delivery: %d %v", n, err)
	}
	// A fresh subprocess proves the queue is independent of process memory.
	cmd := helperCommand(t, dir, "drain")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restart drain: %v %s", err, out)
	}
	if n, err := Drain(ctx, dir, 1, func(context.Context, Record) error { t.Fatal("removed record replayed"); return nil }); n != 0 || err != nil {
		t.Fatalf("empty: %d %v", n, err)
	}
}

func TestValidationAndPrivacy(t *testing.T) {
	ctx := context.Background()
	mutations := []func(*Record){
		func(r *Record) { r.ProjectID = strings.Repeat("A", 64) },
		func(r *Record) { r.EventID = "../event" },
		func(r *Record) { r.Fingerprint = "bad" },
		func(r *Record) { r.WorktreeID = "/tmp/worktree" },
		func(r *Record) { r.Branch = "main" },
		func(r *Record) { r.Kind = "POST" },
		func(r *Record) { r.Tool = "pytest" },
		func(r *Record) { r.OccurredAt = time.Time{} },
		func(r *Record) { r.OccurredAt = time.Date(1970, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", 3600)) },
		func(r *Record) { r.Summary = strings.Repeat("x", 16385) },
		func(r *Record) { n := 256; r.ExitCode = &n },
	}
	for i, mutate := range mutations {
		r := record(i)
		mutate(&r)
		if err := Enqueue(ctx, queueDir(t), r); !errors.Is(err, ErrInvalid) {
			t.Fatalf("validation %d: %v", i, err)
		}
	}
	dir := queueDir(t)
	r := record(1)
	r.Summary = "jane@example.com /tmp/private/file.go session_id=unique-person"
	r.Evidence = strings.Repeat("x", 800) + " password=private-value"
	if err := Enqueue(ctx, dir, r); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, spoolName, r.EventID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"jane@example.com", "/tmp/private", "unique-person", "private-value"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("unredacted %q", forbidden)
		}
	}
	if n, err := Drain(ctx, dir, 1, func(_ context.Context, got Record) error {
		if got.Evidence != "[redacted]" || !strings.Contains(got.Summary, "[PATH]") || len(got.Summary) > 256 {
			t.Fatalf("diagnostics: %#v", got)
		}
		return nil
	}); n != 1 || err != nil {
		t.Fatalf("drain: %d %v", n, err)
	}
}

func TestLimitFairnessAndCapacity(t *testing.T) {
	dir := queueDir(t)
	ctx := context.Background()
	for i := 1; i <= MaxRecords; i++ {
		enqueue(t, dir, i)
	}
	if err := Enqueue(ctx, dir, record(MaxRecords+1)); !errors.Is(err, ErrFull) {
		t.Fatalf("capacity: %v", err)
	}
	enqueue(t, dir, 1) // Duplicate still works at capacity.
	bad := errors.New("persistent DB rejection")
	if n, err := Drain(ctx, dir, 1, func(context.Context, Record) error { return bad }); n != 0 || !errors.Is(err, bad) {
		t.Fatalf("first failure: %d %v", n, err)
	}
	if n, err := Drain(ctx, dir, 1, func(_ context.Context, r Record) error {
		if r.EventID != record(2).EventID {
			t.Fatalf("failed event starved next: %s", r.EventID)
		}
		return nil
	}); n != 1 || err != nil {
		t.Fatalf("next drain: %d %v", n, err)
	}
	enqueue(t, dir, MaxRecords+1)
	if n, err := Drain(ctx, dir, MaxRecords+100, func(context.Context, Record) error { return nil }); n != MaxRecords || err != nil {
		t.Fatalf("bounded drain: %d %v", n, err)
	}
}

func TestCorruptionAndInterruptedWriteRecovery(t *testing.T) {
	dir := queueDir(t)
	enqueue(t, dir, 1)
	root := filepath.Join(dir, spoolName)
	for name, data := range map[string]string{
		"pending.tmp":               "partial interrupted write",
		record(2).EventID + ".json": "{broken",
		record(3).EventID + ".json": strings.Repeat("x", MaxRecordBytes+1),
		"cursor":                    strings.Repeat("x", 100),
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := Drain(context.Background(), dir, 5, func(context.Context, Record) error { return nil }); n != 1 || !errors.Is(err, ErrCorrupt) {
		t.Fatalf("recovery: %d %v", n, err)
	}
	enqueue(t, dir, 4)
	if n, err := Drain(context.Background(), dir, 5, func(context.Context, Record) error { return nil }); n != 1 || err != nil {
		t.Fatalf("after recovery: %d %v", n, err)
	}
}

func TestConcurrentWritersDuringParkedDrain(t *testing.T) {
	dir := queueDir(t)
	enqueue(t, dir, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		n, err := Drain(ctx, dir, 1, func(context.Context, Record) error { close(entered); <-release; return nil })
		if n != 1 {
			err = fmt.Errorf("drained %d: %v", n, err)
		}
		done <- err
	}()
	<-entered
	if _, err := Drain(ctx, dir, 1, func(context.Context, Record) error { t.Error("concurrent delivery"); return nil }); !errors.Is(err, ErrBusy) {
		t.Errorf("concurrent drain: %v", err)
	}
	var wg sync.WaitGroup
	for i := 2; i <= 21; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			if err := Enqueue(ctx, dir, record(id)); err != nil {
				t.Errorf("enqueue %d during DB IO: %v", id, err)
			}
		}(i)
	}
	wg.Wait()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	if n, err := Drain(ctx, dir, MaxRecords, func(_ context.Context, r Record) error {
		if seen[r.EventID] {
			t.Errorf("duplicate replay: %s", r.EventID)
		}
		seen[r.EventID] = true
		return nil
	}); n != 20 || err != nil {
		t.Fatalf("remaining: %d %v", n, err)
	}
}

func TestCancellationAndBusyWriter(t *testing.T) {
	dir := queueDir(t)
	enqueue(t, dir, 1)
	lock, err := acquire(context.Background(), filepath.Join(dir, spoolName), "writer.lock", false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Enqueue(ctx, dir, record(2)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := Enqueue(ctx, dir, record(2)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
	start := time.Now()
	if err := Enqueue(context.Background(), dir, record(2)); !errors.Is(err, ErrBusy) {
		t.Fatalf("busy: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("lock wait exceeded bound")
	}
	lock.Close()
	enqueue(t, dir, 2)
}

func helperCommand(t *testing.T, dir, mode string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestProcessHelper$")
	cmd.Env = append(os.Environ(), "PISPOOL_TEST_DIR="+dir, "PISPOOL_TEST_MODE="+mode)
	return cmd
}

func TestProcessHelper(t *testing.T) {
	dir, mode := os.Getenv("PISPOOL_TEST_DIR"), os.Getenv("PISPOOL_TEST_MODE")
	if dir == "" {
		return
	}
	switch mode {
	case "drain":
		if n, err := Drain(context.Background(), dir, 1, func(_ context.Context, r Record) error {
			if r.EventID != record(1).EventID {
				return ErrInvalid
			}
			return nil
		}); n != 1 || err != nil {
			t.Fatalf("restart: %d %v", n, err)
		}
	case "crash":
		root, err := prepare(context.Background(), dir, true)
		if err != nil {
			t.Fatal(err)
		}
		lock, err := acquire(context.Background(), root, "writer.lock", true)
		if err != nil {
			t.Fatal(err)
		}
		_ = lock
		if err := os.WriteFile(filepath.Join(root, "pending.tmp"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Exit(0) // Simulate process loss with an open lock and unfinished write.
	case "writer":
		for i := 1; i <= 5; i++ {
			enqueue(t, dir, i)
		}
	case "crash-after-delivery", "park-drain":
		_, err := Drain(context.Background(), dir, 1, func(context.Context, Record) error {
			if err := os.WriteFile(filepath.Join(dir, "delivered"), []byte("ack"), 0o600); err != nil {
				return err
			}
			if mode == "crash-after-delivery" {
				os.Exit(0)
			}
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
					return nil
				}
				time.Sleep(2 * time.Millisecond)
			}
			return errors.New("test release timed out")
		})
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("invalid helper mode")
	}
}

func TestProcessCrashAndConcurrentEnqueue(t *testing.T) {
	dir := queueDir(t)
	if out, err := helperCommand(t, dir, "crash").CombinedOutput(); err != nil {
		t.Fatalf("crash helper: %v %s", err, out)
	}
	if err := Enqueue(context.Background(), dir, record(1)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("interrupted write cleanup: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := helperCommand(t, dir, "writer").CombinedOutput(); err != nil {
				t.Errorf("concurrent process: %v %s", err, out)
			}
		}()
	}
	wg.Wait()
	if n, err := Drain(context.Background(), dir, MaxRecords, func(context.Context, Record) error { return nil }); n != 5 || err != nil {
		t.Fatalf("process dedup: %d %v", n, err)
	}
}

func TestProcessReplayLockAndDeliveryCrash(t *testing.T) {
	ctx := context.Background()
	dir := queueDir(t)
	enqueue(t, dir, 1)
	if out, err := helperCommand(t, dir, "crash-after-delivery").CombinedOutput(); err != nil {
		t.Fatalf("delivery crash: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "delivered")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "delivered")); err != nil {
		t.Fatal(err)
	}
	cmd := helperCommand(t, dir, "park-drain")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "delivered")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not enter delivery")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := Drain(ctx, dir, 1, func(context.Context, Record) error { t.Error("two processes delivered same event"); return nil }); !errors.Is(err, ErrBusy) {
		t.Fatalf("drain lock: %v", err)
	}
	enqueue(t, dir, 2)
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if n, err := Drain(ctx, dir, 10, func(_ context.Context, r Record) error {
		if r.EventID != record(2).EventID {
			t.Error("acknowledged event retained")
		}
		return nil
	}); n != 1 || err != nil {
		t.Fatalf("final replay: %d %v", n, err)
	}
}

func TestPrivateFilesystem(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix mode and link tests")
	}
	ctx := context.Background()
	t.Run("runtime mode", func(t *testing.T) {
		dir := queueDir(t)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Enqueue(ctx, dir, record(1)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("public dir: %v", err)
		}
	})
	t.Run("runtime symlink", func(t *testing.T) {
		dir := queueDir(t)
		if err := os.Symlink(t.TempDir(), dir); err != nil {
			t.Fatal(err)
		}
		if err := Enqueue(ctx, dir, record(1)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("symlink dir: %v", err)
		}
	})
	for _, name := range []string{spoolName, filepath.Join(spoolName, "writer.lock"), filepath.Join(spoolName, "drain.lock"), filepath.Join(spoolName, "pending.tmp")} {
		t.Run(name, func(t *testing.T) {
			dir := queueDir(t)
			root, err := prepare(ctx, dir, true)
			if err != nil {
				t.Fatal(err)
			}
			if name == spoolName {
				if err := os.Remove(root); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, []byte("unchanged"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			_ = Enqueue(ctx, dir, record(1))
			_, _ = Drain(ctx, dir, 1, func(context.Context, Record) error { return nil })
			data, err := os.ReadFile(target)
			if err != nil || string(data) != "unchanged" {
				t.Fatalf("followed symlink: %q %v", data, err)
			}
		})
	}
	t.Run("hardlink and file mode", func(t *testing.T) {
		dir := queueDir(t)
		enqueue(t, dir, 1)
		path := filepath.Join(dir, spoolName, record(1).EventID+".json")
		if err := os.Link(path, filepath.Join(t.TempDir(), "linked")); err != nil {
			t.Fatal(err)
		}
		if _, err := Drain(ctx, dir, 1, func(context.Context, Record) error { t.Error("hardlink delivered"); return nil }); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("hardlink: %v", err)
		}
		if err := os.Chmod(filepath.Join(dir, spoolName, "writer.lock"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Enqueue(ctx, dir, record(2)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("public lock: %v", err)
		}
	})
}
