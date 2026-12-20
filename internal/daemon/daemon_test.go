package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func privateTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func startForTest(t *testing.T, dir string) instance {
	t.Helper()
	t.Setenv("WITHERDB_DATABASE_URL", "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, dir) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(7 * time.Second):
			t.Error("Run did not exit")
		}
	})
	deadline, finish := context.WithTimeout(context.Background(), 3*time.Second)
	defer finish()
	for {
		if _, err := Status(deadline, dir); err == nil {
			record, err := readInstance(dir)
			if err != nil {
				t.Fatal(err)
			}
			return record
		}
		if err := pause(deadline); err != nil {
			t.Fatal("daemon did not become ready")
		}
	}
}

func TestRunLifecycleAndAuthentication(t *testing.T) {
	dir := privateTempDir(t)
	record := startForTest(t, dir)
	if err := Run(context.Background(), dir); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second owner: %v", err)
	}
	address, err := Status(context.Background(), dir)
	if err != nil || address != record.Address {
		t.Fatalf("Status = %q, %v", address, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, discoveryName))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("discovery permissions: %v, %v", info, err)
		}
	}
	for _, path := range []string{"/_witherd/status", "/_witherd/stop"} {
		method := http.MethodGet
		if strings.HasSuffix(path, "stop") {
			method = http.MethodPost
		}
		req, _ := http.NewRequest(method, "http://"+address+path, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s: %d", path, res.StatusCode)
		}
	}
	unauthenticatedHook, _ := http.NewRequest(http.MethodPost, "http://"+address+"/v1/hooks/pre-tool", strings.NewReader(`{"tool_name":"Bash"}`))
	unauthenticatedResponse, err := http.DefaultClient.Do(unauthenticatedHook)
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthenticatedResponse.Body.Close()
	if unauthenticatedResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated hook: %d", unauthenticatedResponse.StatusCode)
	}
	wrong := record
	wrong.Secret = strings.Repeat("0", 64)
	if err := control(context.Background(), wrong, http.MethodPost, "/_witherd/stop"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("wrong token: %v", err)
	}
	for _, endpoint := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/healthz", "", 200},
		{"POST", "/v1/hooks/pre-tool", `{"tool_name":"Bash"}`, 200},
		{"POST", "/v1/hooks/post-tool", `{"tool_name":"Bash"}`, 202},
	} {
		req, _ := http.NewRequest(endpoint.method, "http://"+address+endpoint.path, strings.NewReader(endpoint.body))
		if strings.HasPrefix(endpoint.path, "/v1/") {
			req.Header.Set("Authorization", "Bearer "+record.Secret)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != endpoint.status {
			t.Fatalf("%s: %d", endpoint.path, res.StatusCode)
		}
	}
	statsRequest, _ := http.NewRequest(http.MethodGet, "http://"+address+"/_witherd/stats", nil)
	statsRequest.Header.Set("Authorization", "Bearer "+record.Secret)
	statsResponse, err := http.DefaultClient.Do(statsRequest)
	if err != nil {
		t.Fatal(err)
	}
	statsBody, _ := io.ReadAll(statsResponse.Body)
	_ = statsResponse.Body.Close()
	if statsResponse.StatusCode != http.StatusOK || !strings.Contains(string(statsBody), `"observed":1`) {
		t.Fatalf("stats: %d %s", statsResponse.StatusCode, statsBody)
	}
	if err := Stop(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Status(context.Background(), dir); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("status after stop: %v", err)
	}
	if err := Stop(context.Background(), dir); err != nil {
		t.Fatalf("idempotent stop: %v", err)
	}
}

func TestStaleAddressDoesNotAuthenticateAnotherService(t *testing.T) {
	var contacted atomic.Bool
	unrelated := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		contacted.Store(true)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer unrelated.Close()
	dir := privateTempDir(t)
	record := instance{Address: strings.TrimPrefix(unrelated.URL, "http://"), Secret: strings.Repeat("b", 64)}
	if err := publish(dir, record); err != nil {
		t.Fatal(err)
	}
	if _, err := Status(context.Background(), dir); !errors.Is(err, ErrNotRunning) || contacted.Load() {
		t.Fatalf("contacted stale service: %v, %v", contacted.Load(), err)
	}
	if err := control(context.Background(), record, http.MethodGet, "/_witherd/status"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("accepted unrelated 204: %v", err)
	}
}

func TestStopCleansOnlyAbandonedRuntimeFiles(t *testing.T) {
	dir := privateTempDir(t)
	for _, name := range []string{"instance.json", ".instance-123456", ".instance-notes"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("stale"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Stop(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"instance.json", ".instance-123456"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("still present: %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".instance-notes")); err != nil {
		t.Fatal(err)
	}
}

func TestStaleDiscoveryIsReplaced(t *testing.T) {
	dir := privateTempDir(t)
	if err := os.WriteFile(filepath.Join(dir, discoveryName), []byte("{bad json and old secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Stop(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	startForTest(t, dir)
}

func TestPrivateRuntimeAndDiscoveryValidation(t *testing.T) {
	t.Setenv("WITHERDB_RUNTIME_DIR", "relative")
	if _, err := RuntimeDir(); err == nil {
		t.Fatal("relative override accepted")
	}
	dir := privateTempDir(t)
	t.Setenv("WITHERDB_RUNTIME_DIR", dir)
	if actual, err := RuntimeDir(); err != nil || actual != dir {
		t.Fatalf("runtime = %q, %v", actual, err)
	}
	for _, address := range []string{"localhost:1234", "example.com:80", "127.0.0.1:0", "127.0.0.1:65536", "[::1]:80"} {
		if err := publish(dir, instance{Address: address, Secret: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
		if _, err := readInstance(dir); err == nil {
			t.Fatalf("accepted address %q", address)
		}
	}
	if runtime.GOOS != "windows" {
		public := filepath.Join(dir, "public")
		if err := os.Mkdir(public, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := prepareDir(public); err == nil {
			t.Fatal("nonprivate runtime accepted")
		}
		link := filepath.Join(dir, "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		if err := prepareDir(link); err == nil {
			t.Fatal("symlink runtime accepted")
		}
		target := filepath.Join(dir, "target")
		if err := os.WriteFile(target, []byte("do not overwrite"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "owner.lock")); err != nil {
			t.Fatal(err)
		}
		if err := Run(context.Background(), dir); err == nil {
			t.Fatal("symlink lock accepted")
		}
	}
}

func TestControlRefusesRedirectsAndHasDeadline(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Store(true); w.WriteHeader(204) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	record := instance{Address: strings.TrimPrefix(redirect.URL, "http://"), Secret: strings.Repeat("a", 64)}
	if err := control(context.Background(), record, "GET", "/_witherd/status"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("redirect: %v", err)
	}
	if redirected.Load() {
		t.Fatal("control followed a redirect")
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	record.Address = strings.TrimPrefix(slow.URL, "http://")
	began := time.Now()
	if err := control(context.Background(), record, "GET", "/_witherd/status"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("slow endpoint: %v", err)
	}
	if time.Since(began) > 2*time.Second {
		t.Fatal("probe exceeded deadline")
	}
}

func TestStopDoesNotTrustStaleRecordWhileLockHeld(t *testing.T) {
	dir := privateTempDir(t)
	lock, acquired, err := ownerLock(dir)
	if err != nil || !acquired {
		t.Fatalf("lock = %v, %v", acquired, err)
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if err := Stop(ctx, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stop = %v", err)
	}
}

// The subprocess deliberately exits with the HTTP server and lock still live.
func TestOwnerLockAcrossProcessesAndCrash(t *testing.T) {
	if dir := os.Getenv("WITHERDB_TEST_LOCK_HELPER"); dir != "" {
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); os.Exit(0) }()
		if err := Run(context.Background(), dir); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	dir := privateTempDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOwnerLockAcrossProcessesAndCrash$")
	cmd.Env = append(os.Environ(), "WITHERDB_DATABASE_URL=", "WITHERDB_TEST_LOCK_HELPER="+dir)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close(); _ = cmd.Wait() }()
	for {
		if _, err := Status(ctx, dir); err == nil {
			break
		}
		if err := pause(ctx); err != nil {
			t.Fatal("crash helper did not become ready")
		}
	}
	before, err := readInstance(dir)
	if err != nil {
		t.Fatal(err)
	}
	inode, err := os.Stat(filepath.Join(dir, "owner.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), dir); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("competing process: %v", err)
	}
	staleTemp := filepath.Join(dir, ".instance-314159")
	if err := os.WriteFile(staleTemp, []byte("old private data"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = input.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := readInstance(dir); err != nil {
		t.Fatalf("crash should leave discovery: %v", err)
	}
	if _, err := Status(context.Background(), dir); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("stale status: %v", err)
	}
	after := startForTest(t, dir)
	if after.Secret == before.Secret {
		t.Fatal("restart reused the crashed instance secret")
	}
	if _, err := os.Stat(staleTemp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale publication not removed: %v", err)
	}
	currentInode, err := os.Stat(filepath.Join(dir, "owner.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(inode, currentInode) {
		t.Fatal("lock inode changed across crash/restart")
	}
}

func TestCanceledLaunchReapsChild(t *testing.T) {
	if os.Getenv("WITHERDB_TEST_PENDING_START") == "1" {
		time.Sleep(10 * time.Second)
		return
	}
	dir := privateTempDir(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCanceledLaunchReapsChild$")
	cmd.Env = append(os.Environ(), "WITHERDB_TEST_PENDING_START=1")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := launch(ctx, dir, cmd); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("launch: %v", err)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.Success() {
		t.Fatal("canceled launch left a live child")
	}
	if err := Stop(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
}

func TestStartBootstrapContentionHasDeadline(t *testing.T) {
	dir := privateTempDir(t)
	lock, acquired, err := fileLock(dir, "bootstrap.lock")
	if err != nil || !acquired {
		t.Fatalf("bootstrap lock: %v, %v", acquired, err)
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	began := time.Now()
	if _, err := Start(ctx, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended start: %v", err)
	}
	if time.Since(began) > time.Second {
		t.Fatal("start contention exceeded deadline")
	}
	if _, err := os.Stat(filepath.Join(dir, discoveryName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("blocked start published an instance")
	}
}

func TestStartWaitsForInitializingOwner(t *testing.T) {
	dir := privateTempDir(t)
	lock, acquired, err := ownerLock(dir)
	if err != nil || !acquired {
		t.Fatalf("owner lock: %v, %v", acquired, err)
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if _, err := Start(ctx, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("initializing owner: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, discoveryName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("start replaced an initializing owner")
	}
}

func TestCleanupPreservesReplacementDiscovery(t *testing.T) {
	dir := privateTempDir(t)
	replacement := instance{Address: "127.0.0.1:1", Secret: strings.Repeat("a", 64)}
	// Registered first so this assertion runs after startForTest cancels Run.
	t.Cleanup(func() {
		current, err := readInstance(dir)
		if err != nil || current != replacement {
			t.Error("cleanup removed a different instance's discovery")
		}
	})
	startForTest(t, dir)
	if err := publish(dir, replacement); err != nil {
		t.Fatal(err)
	}
}
