package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/beastgotfried/witherdb/internal/hooks"
)

type Server struct {
	server *http.Server
}

func New(address string) *Server {
	return &Server{server: &http.Server{Addr: address, Handler: Handler(), ReadHeaderTimeout: 5 * time.Second}}
}

func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("POST /v1/hooks/pre-tool", preTool)
	mux.HandleFunc("POST /v1/hooks/post-tool", postTool)
	return mux
}

func (s *Server) ListenAndServe() error {
	return s.server.ListenAndServe()
}

func (s *Server) Shutdown(ctx context.Context) error {
	return s.server.Shutdown(ctx)
}

type healthResponse struct {
	Status string `json:"status"`
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(healthResponse{Status: "ok"})
}

func preTool(w http.ResponseWriter, r *http.Request) {
	input, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusOK, hooks.Response{Decision: hooks.Allow, Degraded: true, Reason: "witherDB unavailable; tool continues"})
		return
	}
	if _, err := hooks.ParseEvent(input); err != nil {
		writeJSON(w, http.StatusOK, hooks.Response{Decision: hooks.Allow, Degraded: true, Reason: "witherDB unavailable; tool continues"})
		return
	}
	writeJSON(w, http.StatusOK, hooks.Response{Decision: hooks.Allow})
}

func postTool(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "queued"})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
