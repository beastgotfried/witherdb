package httpapi

import (
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/beastgotfried/witherdb/internal/hooks"
)

type approach struct {
	changed, sampled time.Time
	base             string
	patterns         uint8
	notified         bool
}

// A dedicated daemon must opt in to one set of sibling worktrees. A matching
// project or branch alone does not grant permission to share activity.
func (a *API) EnableSwarm(dir, mode string) bool {
	if !filepath.IsAbs(dir) || filepath.Dir(dir) == dir || filepath.Clean(dir) != dir {
		return false
	}
	switch mode {
	case "explore", "early", "verify":
		a.swarmDir, a.swarmMode = dir, mode
		return true
	}
	return false
}

var pairs = [][3]string{
	{"fetch", "middleware", "fetch and server middleware"},
	{"xhr", "middleware", "XHR and server middleware"},
	{"rename", "file-remove", "file renames and removal"},
	{"rename", "file-write", "file writes and renames"},
}

// Only a fixed vocabulary from the local syntax index can reach the model.
func (a *API) PublishApproach(project, root string, started time.Time, base string, signals []string) {
	var patterns uint8
	for i, pair := range pairs {
		if slices.Contains(signals, pair[0]) && slices.Contains(signals, pair[1]) {
			patterns |= 1 << i
		}
	}
	a.leases.mu.Lock()
	defer a.leases.mu.Unlock()
	for k, l := range a.leases.entries {
		if k.ProjectID != project || l.root != root || l.changed.IsZero() || started.Before(l.changed) || started.Before(l.sampled) {
			continue
		}
		l.base, l.patterns, l.sampled = base, patterns, started
		a.leases.entries[k] = l
	}
}

// Bind the previous snapshot and invalidate all sessions on this root before
// any database operation can fail. A concurrent older scan cannot restore it.
func (a *API) beginApproach(key sessionIdentity, id string, changed bool) approach {
	if a.swarmMode == "" || key.Host != "pi" {
		return approach{}
	}
	r := &a.leases
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.entries[key]
	if !ok || l.id != id || filepath.Dir(l.root) != a.swarmDir {
		return approach{}
	}
	if changed {
		now := r.now()
		for k, v := range r.entries {
			if v.root != l.root || k.ProjectID != key.ProjectID {
				continue
			}
			v.base, v.patterns = "", 0
			if k == key || !v.changed.IsZero() {
				v.changed = now
			}
			r.entries[k] = v
		}
		l.changed = now
	}
	return l.approach
}

func (a *API) approachResult(key sessionIdentity, id string, d hooks.Response, sample approach) hooks.Response {
	if d.Degraded || d.Decision != hooks.Allow || d.Reason != "" || sample.notified || sample.base == "" || sample.patterns == 0 {
		return d
	}
	r := &a.leases
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.entries[key]
	now := r.now()
	if !ok || l.id != id || l.notified || l.changed != sample.changed || !now.Before(l.expires) || now.Sub(sample.sampled) >= 2*time.Minute {
		return d
	}
	threshold := 3
	if a.swarmMode == "early" {
		threshold = 1
	}
	for i, pair := range pairs {
		bit := uint8(1 << i)
		if sample.patterns&bit == 0 {
			continue
		}
		peers := make(map[string]bool)
		for k, v := range r.entries {
			if k.Host == "pi" && k.ProjectID == key.ProjectID && v.root != l.root && v.base == sample.base && v.patterns&bit != 0 && now.Before(v.expires) && now.Sub(v.sampled) < 2*time.Minute {
				peers[v.root] = true
			}
		}
		if len(peers) < threshold {
			continue
		}
		suffix := "Consider a different design if it fits the requirements. Otherwise test an assumption independently."
		if a.swarmMode == "verify" {
			suffix = "Check a boundary case that could invalidate this design. Consider an alternative if the check fails."
		}
		unit := "worktrees"
		if len(peers) == 1 {
			unit = "worktree"
		}
		d.Reason = fmt.Sprintf("Approach overlap: recent TypeScript snapshots here and in %d other active %s include %s. This is not a failure. %s", len(peers), unit, pair[2], suffix)
		l.notified = true
		r.entries[key] = l
		a.approachNotices.Add(1)
		break
	}
	return d
}
