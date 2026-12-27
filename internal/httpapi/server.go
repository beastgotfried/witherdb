package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/beastgotfried/witherdb/internal/app"
	"github.com/beastgotfried/witherdb/internal/hooks"
)

const (
	maxHookBody        = 1 << 20
	defaultConcurrency = 32
)

type Server struct {
	server *http.Server
}

func New(address string) *Server {
	return &Server{server: &http.Server{
		Addr: address, Handler: Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
	}}
}

func (s *Server) ListenAndServe() error {
	return s.server.ListenAndServe()
}

func (s *Server) Shutdown(ctx context.Context) error {
	return s.server.Shutdown(ctx)
}

type API struct {
	swarmDir, swarmMode string
	approachNotices     atomic.Uint64

	token        string
	work         chan struct{}
	leases       leaseRegistry
	runs         [256]sync.Mutex
	observed     atomic.Uint64
	degraded     atomic.Uint64
	overload     atomic.Uint64
	denied       atomic.Uint64
	warnings     atomic.Uint64
	replayed     atomic.Uint64
	replayErrors atomic.Uint64
	service      *app.Service
	refresh      func(app.Project)
}

func NewDaemonAPI(token string) *API {
	return &API{
		token:  token,
		work:   make(chan struct{}, defaultConcurrency),
		leases: leaseRegistry{entries: make(map[sessionIdentity]lease), now: time.Now},
	}
}

func Handler() http.Handler {
	api := &API{work: make(chan struct{}, defaultConcurrency)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	api.registerHooks(mux)
	return mux
}

func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	v1 := http.NewServeMux()
	v1.HandleFunc("POST /v1/sessions/start", a.bounded(a.startSession))
	v1.HandleFunc("POST /v1/sessions/end", a.bounded(a.endSession))
	v1.HandleFunc("POST /v1/agent", a.bounded(a.agent))
	a.registerHooks(v1)
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		if a.token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+a.token)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		v1.ServeHTTP(w, r)
	})
	return mux
}

func (a *API) registerHooks(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/hooks/pre-tool", a.bounded(preTool))
	mux.HandleFunc("POST /v1/hooks/post-tool", a.bounded(a.postTool))
}

type Stats struct {
	ApproachNotices uint64 `json:"approach_notices"`

	LiveLeases     int    `json:"live_leases"`
	Observed       uint64 `json:"observed"`
	Degraded       uint64 `json:"degraded"`
	Overload       uint64 `json:"overloaded"`
	Denied         uint64 `json:"hard_blocks"`
	Warnings       uint64 `json:"soft_warnings"`
	CacheHits      uint64 `json:"cache_hits"`
	CacheMisses    uint64 `json:"cache_misses"`
	PoolBusy       int    `json:"pool_in_use"`
	PoolWaits      int64  `json:"pool_waits"`
	PiWaits        uint64 `json:"pi_waits"`
	PiReplayed     uint64 `json:"pi_replayed"`
	PiReplayErrors uint64 `json:"pi_replay_errors"`
}

func (a *API) ReplayStats(n int, err error) {
	a.replayed.Add(uint64(n))
	if err != nil {
		a.replayErrors.Add(1)
	}
}

func (a *API) Stats() Stats {
	v := Stats{ApproachNotices: a.approachNotices.Load(), LiveLeases: a.leases.live(), Observed: a.observed.Load(), Overload: a.overload.Load(), Degraded: a.degraded.Load(), Denied: a.denied.Load(), Warnings: a.warnings.Load()}
	if a.service != nil {
		v.CacheHits, v.CacheMisses = a.service.CacheStats()
		v.PiWaits = a.service.PiWaits()
		v.PiReplayed, v.PiReplayErrors = a.replayed.Load(), a.replayErrors.Load()
		db := a.service.DB.Stats()
		v.PoolBusy = db.InUse
		v.PoolWaits = db.WaitCount
	}
	return v
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) bounded(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case a.work <- struct{}{}:
			defer func() { <-a.work }()
			next(w, r)
		default:
			// Do not drain a slow request body before the overload response.
			a.overload.Add(1)
			w.Header().Set("Connection", "close")
			if r.URL.Path == "/v1/hooks/pre-tool" {
				degraded(w, "overloaded")
				return
			}
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "overloaded"})
		}
	}
}

func degraded(w http.ResponseWriter, reason string) {
	writeJSON(w, http.StatusOK, hooks.Response{Decision: hooks.Allow, Degraded: true, Reason: reason})
}

func readHook(w http.ResponseWriter, r *http.Request) error {
	input, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBody))
	if err != nil {
		return err
	}
	_, err = hooks.ParseEvent(input)
	return err
}

func preTool(w http.ResponseWriter, r *http.Request) {
	if err := readHook(w, r); err != nil {
		degraded(w, "invalid hook event")
		return
	}
	degraded(w, "policy unavailable")
}

func (a *API) postTool(w http.ResponseWriter, r *http.Request) {
	if err := readHook(w, r); err != nil {
		invalidRequest(w, err)
		return
	}
	a.observed.Add(1)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "observed"})
}

func invalidRequest(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request too large"})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
