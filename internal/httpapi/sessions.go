package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxSessionBody = 4 << 10
	maxLeases      = 1024
	leaseTTL       = 5 * time.Minute
)

type sessionIdentity struct {
	Host       string `json:"host"`
	ProjectID  string `json:"project_id"`
	WorktreeID string `json:"worktree_id"`
	SessionID  string `json:"session_id"`
	RunID      string `json:"run_id"`
}

type lease struct {
	approach
	id      string
	root    string
	expires time.Time
	started int64
}

type leaseRegistry struct {
	mu      sync.Mutex
	entries map[sessionIdentity]lease
	now     func() time.Time
}

func (r *leaseRegistry) start(key sessionIdentity, id, root string) (string, string) {
	return r.startGeneration(key, id, root, 0)
}

func (r *leaseRegistry) startGeneration(key sessionIdentity, id, root string, started int64) (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	current, exists := r.entries[key]
	if exists && started < current.started {
		return "stale", ""
	}
	if exists && started == current.started && now.Before(current.expires) {
		if root != "" {
			current.root = root
		}
		current.expires = now.Add(leaseTTL)
		r.entries[key] = current
		return "reused", current.id
	}
	if !exists && len(r.entries) >= maxLeases {
		r.expireLocked(now)
		if len(r.entries) >= maxLeases {
			return "overloaded", ""
		}
	}
	r.entries[key] = lease{id: id, root: root, expires: now.Add(leaseTTL), started: started}
	return "started", id
}

func (r *leaseRegistry) end(key sessionIdentity, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.entries[key]; ok && current.id == id {
		delete(r.entries, key)
	}
}

func (r *leaseRegistry) live() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expireLocked(r.now())
	return len(r.entries)
}

func (r *leaseRegistry) expireLocked(now time.Time) {
	for key, current := range r.entries {
		if !now.Before(current.expires) {
			delete(r.entries, key)
		}
	}
}

type sessionRequest struct {
	sessionIdentity
	LeaseID *string `json:"lease_id"`
}

func (s *sessionRequest) read(w http.ResponseWriter, r *http.Request) error {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSessionBody))
	if err != nil {
		return err
	}
	if !utf8.Valid(data) || !json.Valid(data) {
		return errors.New("invalid session JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(s); err != nil {
		return err
	}
	for _, value := range []string{s.Host, s.ProjectID, s.WorktreeID, s.SessionID, s.RunID} {
		if strings.TrimSpace(value) == "" || len(value) > 256 || strings.ContainsAny(value, "\x00\r\n\uFFFD") {
			return errors.New("invalid session identity")
		}
	}
	return nil
}

func (a *API) startSession(w http.ResponseWriter, r *http.Request) {
	var input sessionRequest
	if err := input.read(w, r); err != nil || input.LeaseID != nil {
		invalidRequest(w, err)
		return
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "lease unavailable"})
		return
	}
	status, id := a.leases.start(input.sessionIdentity, hex.EncodeToString(raw[:]), "")
	if id == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": status})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": status, "lease_id": id})
}

func (a *API) endSession(w http.ResponseWriter, r *http.Request) {
	var input sessionRequest
	if err := input.read(w, r); err != nil || input.LeaseID == nil {
		invalidRequest(w, err)
		return
	}
	if _, err := hex.DecodeString(*input.LeaseID); err != nil || len(*input.LeaseID) != 32 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid lease ID"})
		return
	}
	a.leases.end(input.sessionIdentity, *input.LeaseID)
	w.WriteHeader(http.StatusNoContent)
}
