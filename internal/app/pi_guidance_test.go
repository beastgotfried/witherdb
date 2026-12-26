package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/postgres"
)

func TestPiOperationalGuidance(t *testing.T) {
	ctx, s, p := fixture(t)
	one, a := piRun(t, ctx, s, p, "operational")
	two, b := piRun(t, ctx, s, p, "peer")
	for i, cmd := range []string{"cd . && npm run submit", "gofmt -w a.go && go test ./...", "env CI=true npm run build", "npm test", "npx tsc --noEmit"} {
		id := string(rune('a' + i))
		a.Event.Action = cmd
		b.Event.Action = cmd
		check := func(run Project, e AgentEvent, key string, want hooks.Decision) {
			t.Helper()
			d, err := piCall(ctx, s, run, e, "pre", key)
			if err != nil || d.Decision != want || d.Degraded {
				t.Errorf("%s %s: %+v %v want %v", cmd, key, d, err, want)
			}
		}
		check(one, a, id, hooks.Allow)
		failure := a
		failure.Event.ToolID = id
		failure.Phase = "failure"
		failure.Event.Failed = true
		d, err := s.AgentTool(ctx, one, failure)
		if err != nil || !strings.Contains(d.Reason, "Receipt:") || strings.Contains(d.Reason, "Confirmed") {
			t.Errorf("missing operational feedback: %s %+v %v", cmd, d, err)
		}
		check(two, b, id+"peer", hooks.Allow)
		check(one, a, id+"retry", hooks.SoftWarn)
		if _, err := piCall(ctx, s, one, a, "post", id+"retry"); err != nil {
			t.Fatal(err)
		}
		check(one, a, id+"cleared", hooks.Allow)
	}
	var count int
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM pi_verdicts").Scan(&count); err != nil || count != 0 {
		t.Fatal("operational verdict", count, err)
	}
}

func TestPiOperationalOrderingAndExpiry(t *testing.T) {
	ctx, s, p := fixture(t)
	run, a := piRun(t, ctx, s, p, "ordering")
	a.Event.Action = "cd . && npm run build"
	call := func(phase, id string, want hooks.Decision) {
		t.Helper()
		d, err := piCall(ctx, s, run, a, phase, id)
		if err != nil || d.Decision != want {
			t.Fatal(id, phase, d, err)
		}
	}
	call("pre", "old", hooks.Allow)
	call("pre", "new", hooks.Allow)
	call("failure", "new", hooks.Allow)
	call("post", "old", hooks.Allow)
	call("pre", "retry", hooks.SoftWarn)
	if _, err := s.DB.ExecContext(ctx, "SELECT wither_partitions(((now() AT TIME ZONE 'UTC')::date-1))"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, "UPDATE event_log SET occurred_at=clock_timestamp()-interval '6 minutes' WHERE event_type='tool_result' AND payload->>'result'='failed'"); err != nil {
		t.Fatal(err)
	}
	call("pre", "expired", hooks.Allow)
	call("post", "expired", hooks.Allow)
	if rows, err := s.Call(ctx, run, "receipts", Request{}); err != nil || len(rows.([]postgres.Memory)) != 0 {
		t.Fatal(rows, err)
	}
}

func TestPiOperationalFreshness(t *testing.T) {
	ctx, s, p := fixture(t)
	run, a := piRun(t, ctx, s, p, "stale")
	a.Event.Action = "npm run build"
	if err := os.WriteFile(filepath.Join(p.Root, "app.ts"), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := piCall(ctx, s, run, a, "pre", "build"); err != nil {
		t.Fatal(err)
	}
	if _, err := piCall(ctx, s, run, a, "failure", "build"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Root, "app.ts"), []byte("good"), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := piCall(ctx, s, run, a, "pre", "changed")
	if err != nil || d.Decision != hooks.Allow {
		t.Fatalf("stale warning %+v %v", d, err)
	}
}
