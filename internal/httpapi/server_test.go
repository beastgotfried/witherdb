package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHealthz(t *testing.T) {
	req := httptest.NewRequest("GET", "/healthz", nil)
	res := httptest.NewRecorder()
	New("").server.Handler.ServeHTTP(res, req)
	if res.Code != 200 {
		t.Fatalf("status = %d, want 200", res.Code)
	}
	if got := res.Body.String(); got != "{\"status\":\"ok\"}\n" {
		t.Fatalf("body = %q", got)
	}
}

func TestPreToolAllowsValidEvent(t *testing.T) {
	req := httptest.NewRequest("POST", "/v1/hooks/pre-tool", strings.NewReader(`{"tool_name":"Bash"}`))
	res := httptest.NewRecorder()
	New("").server.Handler.ServeHTTP(res, req)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"decision":"allow"`) || !strings.Contains(res.Body.String(), `"degraded":true`) {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestPreToolFailsOpenOnInvalidEvent(t *testing.T) {
	handler := New("").server.Handler
	for _, input := range []string{"{", "null", `{"tool_name":" "}`, `{"tool_name":"Bash"}` + strings.Repeat(" ", maxHookBody)} {
		req := httptest.NewRequest(http.MethodPost, "/v1/hooks/pre-tool", strings.NewReader(input))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		var got struct {
			Decision string
			Degraded bool
			Reason   string
		}
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || res.Code != 200 || got.Decision != "allow" || !got.Degraded || got.Reason != "invalid hook event" {
			t.Fatalf("status=%d body=%s", res.Code, res.Body)
		}
	}
}

func TestPostToolObservesEvent(t *testing.T) {
	req := httptest.NewRequest("POST", "/v1/hooks/post-tool", strings.NewReader(`{"tool_name":"Bash"}`))
	res := httptest.NewRecorder()
	New("").server.Handler.ServeHTTP(res, req)
	if res.Code != 202 || !strings.Contains(res.Body.String(), `"status":"observed"`) {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestStandaloneDoesNotExposeDaemonRoutes(t *testing.T) {
	handler := New("").server.Handler
	for _, path := range []string{"/v1/sessions/start", "/v1/sessions/end", "/_witherd/stats", "/v1/agent"} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest("POST", path, nil))
		if res.Code != http.StatusNotFound {
			t.Errorf("%s status %d, want not found", path, res.Code)
		}
	}
}

func TestSessionCapacityAndValidation(t *testing.T) {
	api := NewDaemonAPI("secret")
	handler := api.Handler()
	start := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/v1/sessions/start", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	const body = `{"host":"pi","session_id":"same","project_id":"p","worktree_id":"w","run_id":"run"}`
	for _, bad := range []string{"null", "{}", body + body, strings.Replace(body, "pi", "   ", 1), strings.Replace(body, "pi", string([]byte{0xff}), 1), strings.Replace(body, "pi", strings.Repeat("x", 257), 1)} {
		if code := start(bad); code != 400 {
			t.Fatalf("invalid session returned %d", code)
		}
	}
	if code := start(body + strings.Repeat(" ", 4096)); code != 413 {
		t.Fatalf("oversized session returned %d", code)
	}
	for i := 0; i < 500; i++ {
		if code := start(strings.Replace(body, `"run"`, fmt.Sprintf(`"run-%d"`, i), 1)); code != 200 {
			t.Fatalf("session %d: status %d", i, code)
		}
	}
	if got := api.Stats().LiveLeases; got != 500 {
		t.Fatalf("live leases: %d", got)
	}
}

func TestAuthenticatedRoutesAndSessionLifecycle(t *testing.T) {
	api := NewDaemonAPI("secret")
	handler := api.Handler()
	identity := `{"host":"h","project_id":"p","worktree_id":"w","session_id":"s","run_id":"r"}`
	request := func(method, path, body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	if res := request("GET", "/healthz", "", ""); res.Code != http.StatusOK {
		t.Fatalf("healthz = %d", res.Code)
	}
	if res := request("POST", "/v1/sessions/start", identity, ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated session = %d", res.Code)
	}
	first := request("POST", "/v1/sessions/start", identity, "secret")
	if first.Code != http.StatusOK {
		t.Fatalf("first start = %d", first.Code)
	}
	var started struct {
		Status  string `json:"status"`
		LeaseID string `json:"lease_id"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &started); err != nil || started.Status != "started" || started.LeaseID == "" {
		t.Fatalf("first response = %s, %v", first.Body, err)
	}
	second := request("POST", "/v1/sessions/start", identity, "secret")
	var reused struct {
		Status  string `json:"status"`
		LeaseID string `json:"lease_id"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &reused); err != nil || second.Code != http.StatusOK || reused.Status != "reused" || reused.LeaseID != started.LeaseID {
		t.Fatalf("retry response = %d %s, %v", second.Code, second.Body, err)
	}
	end := `{"host":"h","project_id":"p","worktree_id":"w","session_id":"s","run_id":"r","lease_id":"` + started.LeaseID + `"}`
	if res := request("POST", "/v1/sessions/end", end, "secret"); res.Code != http.StatusNoContent {
		t.Fatalf("end = %d", res.Code)
	}
	if res := request("POST", "/v1/sessions/end", end, "secret"); res.Code != 204 {
		t.Fatalf("duplicate end = %d", res.Code)
	}
	if res := request("POST", "/v1/sessions/end", identity, "secret"); res.Code != 400 {
		t.Fatalf("end without lease = %d", res.Code)
	}
	if got := api.Stats().LiveLeases; got != 0 {
		t.Fatalf("live leases = %d", got)
	}
}

func TestSessionIdentitySeparatesAgentsAndWorktrees(t *testing.T) {
	api := NewDaemonAPI("secret")
	handler := api.Handler()
	const body = `{"host":"pi","session_id":"same","project_id":"p","worktree_id":"w","run_id":"run"}`
	for _, field := range []string{"", "host", "session_id", "project_id", "worktree_id", "run_id"} {
		input := strings.Replace(body, `"`+field+`":"`, `"`+field+`":"other-`, 1)
		req := httptest.NewRequest(http.MethodPost, "/v1/sessions/start", strings.NewReader(input))
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"started"`) {
			t.Fatalf("identity field %q: %d %s", field, w.Code, w.Body)
		}
	}
	if n := api.Stats().LiveLeases; n != 6 {
		t.Fatalf("got %d leases, want 6", n)
	}
}

func TestReconciliationUsesOnlyLiveLocalRoots(t *testing.T) {
	api := NewDaemonAPI("test")
	now := time.Now()
	api.leases.now = func() time.Time { return now }
	key := sessionIdentity{ProjectID: "p", RunID: "1"}
	api.leases.start(key, "a", "/checkout")
	api.leases.start(sessionIdentity{ProjectID: "unknown"}, "b", "")
	other := key
	other.RunID = "2"
	api.leases.start(other, "c", "/checkout")
	api.leases.end(key, "a")
	if roots := api.ActiveWorktrees(); len(roots) != 1 || roots["/checkout"] != "p" {
		t.Fatal(roots)
	}
	now = now.Add(leaseTTL)
	if len(api.ActiveWorktrees()) != 0 {
		t.Fatal("expired path retained")
	}
}

func TestSessionsExpireAndOldEndCannotCloseReplacement(t *testing.T) {
	now := time.Unix(100, 0)
	api := NewDaemonAPI("secret")
	api.leases.now = func() time.Time { return now }
	handler := api.Handler()
	identity := func(session string) string {
		return `{"host":"h","project_id":"p","worktree_id":"w","session_id":"` + session + `","run_id":"r"}`
	}
	start := func(body string) (int, map[string]string) {
		req := httptest.NewRequest("POST", "/v1/sessions/start", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		var value map[string]string
		_ = json.Unmarshal(res.Body.Bytes(), &value)
		return res.Code, value
	}
	_, first := start(identity("one"))
	for i := 1; i < maxLeases; i++ {
		if code, _ := start(identity(fmt.Sprint(i))); code != http.StatusOK {
			t.Fatalf("session %d: status %d", i, code)
		}
	}
	if code, _ := start(identity("overflow")); code != http.StatusServiceUnavailable {
		t.Fatalf("capacity status %d", code)
	}
	now = now.Add(leaseTTL - time.Second)
	if code, reused := start(identity("one")); code != http.StatusOK || reused["lease_id"] != first["lease_id"] {
		t.Fatal("renewal at capacity failed")
	}
	now = now.Add(time.Second)
	if got := api.Stats().LiveLeases; got != 1 {
		t.Fatalf("renewal left %d leases", got)
	}
	now = now.Add(leaseTTL)
	if code, replacement := start(identity("one")); code != http.StatusOK || replacement["lease_id"] == first["lease_id"] {
		t.Fatalf("expired lease did not free capacity: %d", code)
	}
	end := `{"host":"h","project_id":"p","worktree_id":"w","session_id":"one","run_id":"r","lease_id":"` + first["lease_id"] + `"}`
	req := httptest.NewRequest("POST", "/v1/sessions/end", strings.NewReader(end))
	req.Header.Set("Authorization", "Bearer secret")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusNoContent {
		t.Fatalf("old end = %d", res.Code)
	}
	if api.Stats().LiveLeases != 1 {
		t.Fatal("old end closed replacement")
	}
}

func TestConcurrentSessionRetriesReuseLease(t *testing.T) {
	api := NewDaemonAPI("secret")
	handler := api.Handler()
	body := `{"host":"h","project_id":"p","worktree_id":"w","session_id":"s","run_id":"r"}`
	const attempts = 20
	responses := make(chan map[string]string, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("POST", "/v1/sessions/start", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer secret")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != http.StatusOK {
				responses <- map[string]string{"status": "error"}
				return
			}
			var value map[string]string
			_ = json.Unmarshal(res.Body.Bytes(), &value)
			responses <- value
		}()
	}
	wg.Wait()
	close(responses)
	leaseID := ""
	started := 0
	for value := range responses {
		if value["lease_id"] == "" {
			t.Fatalf("missing lease: %#v", value)
		}
		if leaseID == "" {
			leaseID = value["lease_id"]
		}
		if value["lease_id"] != leaseID {
			t.Fatal("concurrent retries created different leases")
		}
		if value["status"] == "started" {
			started++
		}
	}
	if started != 1 {
		t.Fatalf("started responses = %d", started)
	}
}

func TestPostToolValidationAndSize(t *testing.T) {
	api := NewDaemonAPI("secret")
	handler := api.Handler()
	request := func(body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/hooks/post-tool", body)
		req.Header.Set("Authorization", "Bearer secret")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	if res := request(strings.NewReader(`{}`)); res.Code != http.StatusBadRequest {
		t.Fatalf("missing tool_name = %d", res.Code)
	}
	if res := request(strings.NewReader(`{"tool_name":"Bash"}` + strings.Repeat(" ", maxHookBody))); res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized post = %d", res.Code)
	}
	if got := api.Stats().Observed; got != 0 {
		t.Fatalf("observed invalid event = %d", got)
	}
	if res := request(strings.NewReader(`{"tool_name":"Bash"}`)); res.Code != http.StatusAccepted {
		t.Fatalf("valid post = %d", res.Code)
	}
	if got := api.Stats().Observed; got != 1 {
		t.Fatalf("observed count = %d", got)
	}
}

func TestPreToolSaturationFailsOpen(t *testing.T) {
	api := NewDaemonAPI("secret")
	api.work = make(chan struct{}, 1)
	handler := api.Handler()
	call := func(path string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/"+path, body)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	waiting := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	done := make(chan int, 1)
	go func() {
		done <- call("hooks/post-tool", &delayedBody{waiting, release}).Code
	}()
	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not start")
	}
	for _, path := range []string{"sessions/start", "sessions/end", "hooks/post-tool", "agent"} {
		if res := call(path, nil); res.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s got %d", path, res.Code)
		}
	}
	res := call("hooks/pre-tool", nil)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"decision":"allow"`) || !strings.Contains(res.Body.String(), `"degraded":true`) {
		t.Fatalf("saturated pre = %d %s", res.Code, res.Body)
	}
	unblock()
	select {
	case code := <-done:
		if code != 400 {
			t.Fatalf("empty body: %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("slot not released")
	}
	if res := call("hooks/post-tool", strings.NewReader(`{"tool_name":"Bash"}`)); res.Code != 202 {
		t.Fatal("did not recover from saturation")
	}
}

type delayedBody struct {
	waiting chan struct{}
	release chan struct{}
}

func (r *delayedBody) Read([]byte) (int, error) {
	close(r.waiting)
	<-r.release
	return 0, io.EOF
}
