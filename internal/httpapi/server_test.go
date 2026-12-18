package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthz(t *testing.T) {
	req := httptest.NewRequest("GET", "/healthz", nil)
	res := httptest.NewRecorder()
	healthz(res, req)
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
	preTool(res, req)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"decision":"allow"`) {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestPreToolFailsOpenOnInvalidEvent(t *testing.T) {
	req := httptest.NewRequest("POST", "/v1/hooks/pre-tool", strings.NewReader("{"))
	res := httptest.NewRecorder()
	preTool(res, req)
	body := res.Body.String()
	if res.Code != 200 || !strings.Contains(body, `"decision":"allow"`) || !strings.Contains(body, `"degraded":true`) {
		t.Fatalf("status=%d body=%s", res.Code, body)
	}
}

func TestPostToolQueuesEvent(t *testing.T) {
	req := httptest.NewRequest("POST", "/v1/hooks/post-tool", strings.NewReader(`{}`))
	res := httptest.NewRecorder()
	postTool(res, req)
	if res.Code != 202 {
		t.Fatalf("status = %d, want 202", res.Code)
	}
}
