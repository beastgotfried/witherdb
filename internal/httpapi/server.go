package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

type Server struct {
	server *http.Server
}

func New(address string) *Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	return &Server{server: &http.Server{Addr: address, Handler: mux, ReadHeaderTimeout: 5 * time.Second}}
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
