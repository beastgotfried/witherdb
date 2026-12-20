package main

import (
	"context"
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

func TestDaemonCommandUsage(t *testing.T) {
	for _, args := range [][]string{{"daemon"}, {"daemon", "unknown"}, {"daemon", "start", "extra"}} {
		if err := run(args); err == nil || !strings.Contains(err.Error(), "daemon start|status|stats|stop|run") {
			t.Fatalf("run(%v) = %v", args, err)
		}
	}
}

func TestCompiledDaemonLifecycle(t *testing.T) {
	buildDir := t.TempDir()
	binary := filepath.Join(buildDir, "witherdb")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	dir := filepath.Join(t.TempDir(), "runtime")
	cwd := t.TempDir()
	invoke := func(command string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "daemon", command)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "WITHERDB_DATABASE_URL=", "WITHERDB_RUNTIME_DIR="+dir)
		output, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(output)), err
	}
	t.Cleanup(func() {
		if output, err := invoke("stop"); err != nil {
			t.Errorf("cleanup stop: %v, %s", err, output)
		}
	})
	if output, err := invoke("status"); err != nil || output != "witherd stopped" {
		t.Fatalf("initial status: %v, %q", err, output)
	}
	const starters = 16
	results := make(chan string, starters)
	var wg sync.WaitGroup
	for i := 0; i < starters; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			output, err := invoke("start")
			if err != nil {
				results <- fmt.Sprintf("ERROR %v: %s", err, output)
				return
			}
			results <- output
		}()
	}
	wg.Wait()
	close(results)
	running := ""
	for result := range results {
		if !strings.HasPrefix(result, "witherd running at http://127.0.0.1:") {
			t.Fatalf("start output = %q", result)
		}
		if running == "" {
			running = result
		}
		if result != running {
			t.Fatalf("starters found different instances: %q, %q", running, result)
		}
	}
	if output, err := invoke("status"); err != nil || output != running {
		t.Fatalf("live status: %v, %q", err, output)
	}
	cwd = t.TempDir()
	if output, err := invoke("start"); err != nil || output != running {
		t.Fatalf("start from other cwd: %v, %q", err, output)
	}
	if output, err := invoke("stop"); err != nil || output != "witherd stopped" {
		t.Fatalf("stop: %v, %q", err, output)
	}
	if _, err := os.Stat(filepath.Join(dir, "instance.json")); !os.IsNotExist(err) {
		t.Fatalf("discovery remains after shutdown: %v", err)
	}
	if output, err := invoke("status"); err != nil || output != "witherd stopped" {
		t.Fatalf("stopped status: %v, %q", err, output)
	}
	if err := os.WriteFile(filepath.Join(dir, "instance.json"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := invoke("start"); err != nil || !strings.HasPrefix(output, "witherd running at http://127.0.0.1:") {
		t.Fatalf("restart: %v, %q", err, output)
	}
	if _, err := invoke("stop"); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	} // os.Interrupt cannot be delivered by os.Process on Windows.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	foreground := exec.CommandContext(ctx, binary, "daemon", "run")
	foreground.Dir = cwd
	foreground.Env = append(os.Environ(), "WITHERDB_RUNTIME_DIR="+dir)
	if err := foreground.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- foreground.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		output, err := invoke("status")
		if err == nil && strings.HasPrefix(output, "witherd running at") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("foreground daemon did not become ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := foreground.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("foreground signal shutdown: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("foreground daemon did not stop on interrupt")
	}
	if output, err := invoke("status"); err != nil || output != "witherd stopped" {
		t.Fatalf("signal shutdown status: %v, %q", err, output)
	}
}
