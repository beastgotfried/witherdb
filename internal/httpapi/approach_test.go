package httpapi

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/app"
	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/integration"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestSwarmMutationDuringOutage(t *testing.T) {
	db, err := sql.Open("pgx", "postgres://localhost/unused")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	a := NewDaemonAPI("test")
	a.Enable(app.New(db), nil)
	ctx := context.Background()
	p, err := app.Locate(ctx, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	a.EnableSwarm(filepath.Dir(p.Root), "early")
	now := time.Unix(1, 0)
	a.leases.now = func() time.Time { return now }
	owner := sessionIdentity{ProjectID: p.ID, Host: "pi", WorktreeID: gate.Digest([]byte(p.Root)), SessionID: "owner", RunID: "owner"}
	peer := owner
	peer.SessionID = "peer"
	peerRoot := filepath.Join(filepath.Dir(p.Root), "peer")
	for k, root := range map[sessionIdentity]string{owner: p.Root, peer: peerRoot} {
		a.leases.start(k, k.SessionID, root)
		a.beginApproach(k, k.SessionID, true)
		a.PublishApproach(p.ID, root, now, "main", []string{"fetch", "middleware"})
	}
	start := now
	now = now.Add(time.Second)
	event := app.AgentEvent{Host: "pi", Phase: "post", Event: integration.Event{CWD: p.Root, SessionID: "owner", RunID: "owner", ToolName: "write", Action: "write file"}}
	if d, err := a.route(ctx, event); err == nil || !d.Degraded {
		t.Fatalf("expected offline response: %+v %v", d, err)
	}
	a.PublishApproach(p.ID, p.Root, start, "main", []string{"fetch", "middleware"})
	if d := a.approachResult(peer, "peer", hooks.Response{Decision: hooks.Allow}, a.beginApproach(peer, "peer", false)); d.Reason != "" {
		t.Fatal("obsolete peer", d)
	}
}

func TestSwarmAdvisoryScope(t *testing.T) {
	now := time.Unix(100, 0)
	api := NewDaemonAPI("test")
	api.leases.now = func() time.Time { return now }
	api.EnableSwarm("/lanes", "explore")
	add := func(id, root, project, base string, signals ...string) sessionIdentity {
		key := sessionIdentity{Host: "pi", SessionID: id, ProjectID: project}
		api.leases.start(key, id, root)
		api.beginApproach(key, id, true)
		now = now.Add(time.Millisecond)
		api.PublishApproach(project, root, now, base, signals)
		return key
	}
	pair := []string{"fetch", "middleware"}
	owner := add("me", "/lanes/a", "p", "main", pair...)
	add("dup", "/lanes/a", "p", "main", pair...)
	add("b", "/lanes/b", "p", "main", pair...)
	add("bb", "/lanes/b", "p", "main", pair...)
	add("c", "/lanes/c", "p", "main", pair...)
	add("foreign", "/lanes/other", "other", "main", pair...)
	add("other", "/lanes/d", "p", "other", pair...)
	add("outside", "/lanes2/e", "p", "main", pair...)
	add("unrelated", "/lanes/f", "p", "main", "fetch", "rename")
	allow := hooks.Response{Decision: hooks.Allow}
	get := func() hooks.Response {
		return api.approachResult(owner, "me", allow, api.beginApproach(owner, "me", false))
	}
	if got := get(); got != allow {
		t.Fatal(got)
	}
	peer := add("matching", "/lanes/g", "p", "main", pair...)
	api.leases.end(peer, "matching")
	if got := get(); got != allow {
		t.Fatal("ended", got)
	}
	add("last", "/lanes/g", "p", "main", pair...)
	for _, d := range []hooks.Response{{Decision: hooks.HardBlock}, {Decision: hooks.SoftWarn}, {Decision: hooks.Allow, Degraded: true}, {Decision: hooks.Allow, Reason: "receipt"}} {
		if got := api.approachResult(owner, "me", d, api.beginApproach(owner, "me", false)); got != d {
			t.Fatal(got)
		}
	}
	if got := api.approachResult(owner, "old", allow, api.beginApproach(owner, "old", false)); got != allow {
		t.Fatal(got)
	}
	var wg sync.WaitGroup
	replies := make(chan hooks.Response, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); replies <- get() }()
	}
	wg.Wait()
	close(replies)
	count := 0
	for d := range replies {
		if d.Decision != hooks.Allow {
			t.Fatal(d)
		}
		if d.Reason != "" {
			count++
			if !strings.Contains(d.Reason, "3 other active worktrees") || strings.Contains(d.Reason, "/lanes") || !strings.Contains(d.Reason, "middleware") {
				t.Fatal(d)
			}
		}
	}
	if count != 1 || api.Stats().ApproachNotices != 1 {
		t.Fatal(count, api.Stats())
	}
}

func TestSwarmInvalidation(t *testing.T) {
	for _, mode := range []string{"", "unknown", "early", "verify"} {
		t.Run(mode, func(t *testing.T) {
			api := NewDaemonAPI("test")
			now := time.Unix(100, 0)
			api.leases.now = func() time.Time { return now }
			api.EnableSwarm("/lanes", mode)
			allow := hooks.Response{Decision: hooks.Allow}
			owner := sessionIdentity{Host: "pi", ProjectID: "p", SessionID: "0"}
			get := func() hooks.Response {
				return api.approachResult(owner, "0", allow, api.beginApproach(owner, "0", false))
			}
			start := now
			for i := 0; i < 4; i++ {
				key := owner
				key.SessionID = fmt.Sprint(i)
				root := "/lanes/" + key.SessionID
				api.leases.start(key, key.SessionID, root)
				now = now.Add(time.Millisecond)
				api.beginApproach(key, key.SessionID, true)
				api.PublishApproach("p", root, start, "base", []string{"rename", "file-remove"})
			}
			if got := get(); got != allow {
				t.Fatal("stale scan", got)
			}
			publish := func() {
				for i := 0; i < 4; i++ {
					api.PublishApproach("p", fmt.Sprintf("/lanes/%d", i), now, "base", []string{"rename", "file-remove"})
				}
			}
			publish()
			api.PublishApproach("p", "/lanes/0", now, "", nil)
			if got := get(); got != allow {
				t.Fatal("failed scan", got)
			}
			publish()
			now = now.Add(2 * time.Minute)
			if got := get(); got != allow {
				t.Fatal("expired", got)
			}
			publish()
			got := get()
			if (mode == "early" || mode == "verify") != (got.Reason != "") || got.Decision != hooks.Allow {
				t.Fatal(got)
			}
		})
	}
}
