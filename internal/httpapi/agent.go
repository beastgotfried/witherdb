package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/beastgotfried/witherdb/internal/app"
	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
)

func (a *API) Enable(service *app.Service, refresh func(app.Project)) {
	a.service = service
	a.refresh = refresh
}

// PostgreSQL stores only path IDs. Only this process knows which checkouts it can read.
func (a *API) ActiveWorktrees() map[string]string {
	a.leases.mu.Lock()
	defer a.leases.mu.Unlock()
	a.leases.expireLocked(a.leases.now())
	roots := make(map[string]string)
	for key, v := range a.leases.entries {
		if v.root != "" {
			roots[v.root] = key.ProjectID
		}
	}
	return roots
}

func (a *API) agent(w http.ResponseWriter, r *http.Request) {
	var input app.AgentEvent
	failed := true
	defer func() {
		if failed {
			a.degraded.Add(1)
		}
	}()
	if a.service == nil {
		degraded(w, "GATE_UNAVAILABLE")
		return
	}
	body := http.MaxBytesReader(w, r.Body, maxHookBody)
	defer body.Close()
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || input.Validate() != nil {
		degraded(w, "invalid agent event")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		degraded(w, "invalid agent event")
		return
	}
	wait := 2 * time.Second
	if input.Phase == "pre" {
		wait = 250 * time.Millisecond
		if input.Host == "pi" && input.Event.ToolName == "bash" {
			wait = 2200 * time.Millisecond
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	response, err := a.route(ctx, input)
	if err != nil || ctx.Err() != nil {
		degraded(w, "GATE_UNAVAILABLE")
		return
	}
	failed = response.Degraded
	switch response.Decision {
	case hooks.HardBlock:
		a.denied.Add(1)
	case hooks.SoftWarn:
		a.warnings.Add(1)
	}
	writeJSON(w, http.StatusOK, response)
}

func (a *API) route(ctx context.Context, input app.AgentEvent) (hooks.Response, error) {
	e := input.Event
	p, err := app.Locate(ctx, e.CWD, input.Parent)
	if err != nil {
		return app.Unavailable(), err
	}
	key := sessionIdentity{Host: input.Host, ProjectID: p.ID, WorktreeID: gate.Digest([]byte(p.Root)), SessionID: e.SessionID, RunID: e.RunID}
	p.Branch = input.Branch(p)
	// Stripes keep the lock set bounded across registration, renewal and end.
	stripe := sha256.Sum256([]byte(p.Branch))
	lock := &a.runs[stripe[0]]
	lock.Lock()
	locked := true
	defer func() {
		if locked {
			lock.Unlock()
		}
	}()
	if ctx.Err() != nil {
		return app.Unavailable(), ctx.Err()
	}
	if input.Phase == "end" || input.Phase == "subend" {
		if input.LeaseID == "" {
			return hooks.Response{Decision: hooks.Allow}, nil
		}
		a.leases.mu.Lock()
		current, ok := a.leases.entries[key]
		a.leases.mu.Unlock()
		if !ok && input.Host == "pi" {
			return hooks.Response{Decision: hooks.Allow}, a.service.EndRun(ctx, p, input, input.LeaseID)
		}
		if !ok || current.id != input.LeaseID {
			return hooks.Response{Decision: hooks.Allow}, nil
		}
		input.LeaseID = current.id
		if err := a.service.EndRun(ctx, p, input, input.LeaseID); err != nil {
			return app.Unavailable(), err
		}
		a.leases.end(key, current.id)
		return hooks.Response{Decision: hooks.Allow}, nil
	}
	var raw [16]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return app.Unavailable(), err
	}
	status, id := a.leases.startGeneration(key, hex.EncodeToString(raw[:]), p.Root, e.PiStarted)
	if status == "stale" {
		return app.Unavailable(), nil
	}
	if status == "overloaded" {
		return app.Unavailable(), nil
	}
	var sample approach
	if input.Host == "pi" && (input.Phase == "post" || input.Phase == "failure") && (e.ToolName == "read" || e.ToolName == "edit" || e.ToolName == "write" || e.ToolName == "bash") {
		sample = a.beginApproach(key, id, e.ToolName != "read")
	}
	ready := false
	if status == "reused" {
		ready, err = a.service.RenewRun(ctx, p, id, e.PiStarted)
		if err != nil {
			return app.Unavailable(), err
		}
	}
	if !ready {
		if _, err = a.service.BeginRun(ctx, p, input, id); err != nil {
			a.leases.end(key, id)
			return app.Unavailable(), err
		}
		if a.refresh != nil {
			a.refresh(p)
		}
	}
	if input.Phase == "start" || input.Phase == "substart" {
		return hooks.Response{Decision: hooks.Allow, LeaseID: id}, nil
	}
	// A waiting Pi pre-hook must not exclude the leader's result on the same lock stripe.
	if input.Host == "pi" && input.Phase == "pre" && e.ToolName == "bash" {
		lock.Unlock()
		locked = false
	}
	d, err := a.service.AgentTool(ctx, p, input)
	if err == nil && !d.Degraded {
		d.LeaseID = id
	}
	if err == nil && input.Phase != "pre" {
		a.observed.Add(1)
		d = a.approachResult(key, id, d, sample)
		// Bash can create, remove or rename files even on a failed exit.
		if a.refresh != nil && (len(e.Files) > 0 || input.Host == "pi" && e.ToolName == "bash") {
			a.refresh(p)
		}
	}
	return d, err
}
