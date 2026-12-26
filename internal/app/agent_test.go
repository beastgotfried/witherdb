package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/integration"
)

func TestHostSession(t *testing.T) {
	ctx, s, p := fixture(t)
	input := AgentEvent{Host: "claude", Phase: "start", Event: integration.Event{CWD: p.Root, SessionID: "root", RunID: "root"}}
	begin := func(a AgentEvent, lease string) Project {
		t.Helper()
		run, err := s.BeginRun(ctx, p, a, lease)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	root := begin(input, "first")
	if root.Branch == "main" || begin(input, "first").Branch != root.Branch {
		t.Fatal("wrong branch")
	}
	child := input
	child.Phase = "substart"
	child.Event.RunID = "a"
	a := begin(child, "child")
	sibling := child
	sibling.Event.RunID = "b"
	b := begin(sibling, "sibling")
	if a.Branch == b.Branch || a.Branch == root.Branch {
		t.Fatal("branch alias")
	}
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(p.Root, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.go", "a")
	write("b.go", "b")
	fail, pass := 1, 0
	tool := func(run Project, phase, id string, code *int, want hooks.Decision, files ...string) {
		t.Helper()
		ev := child
		ev.Phase = phase
		ev.Event.ToolName = "Bash"
		ev.Event.Action = "go test ./..."
		ev.Event.Files = files
		ev.Event.ToolID = id
		ev.Event.ExitCode = code
		ev.Event.Failed = phase == "failure"
		ev.Event.Evidence = "test mismatch"
		if run == b {
			ev.Event.RunID = "b"
		}
		got, err := s.AgentTool(ctx, run, ev)
		if err != nil || got.Decision != want {
			t.Fatalf("%s %s: %+v %v, want %s", phase, id, got, err, want)
		}
	}
	tool(a, "pre", "1", nil, hooks.Allow, "a.go")
	tool(a, "failure", "1", &fail, hooks.Allow, "a.go")
	tool(a, "failure", "1", &fail, hooks.Allow, "a.go")
	tool(a, "pre", "2", nil, hooks.HardBlock, "a.go")
	sessions, err := s.sessions(ctx, p, 10)
	if err != nil || len(sessions) != 3 {
		t.Fatal(sessions, err)
	}
	if branch, err := s.SessionBranch(ctx, p, "claude", "root", "a"); err != nil || branch != a.Branch {
		t.Fatal("session mapping", branch, err)
	}
	var receipt string
	if err := s.DB.QueryRowContext(ctx, "SELECT event_id FROM failure_receipts").Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Call(ctx, b, "override", Request{ReceiptID: receipt, Override: "other"}); err == nil {
		t.Fatal("sibling override")
	}
	if _, err := s.Call(ctx, a, "override", Request{ReceiptID: receipt, Override: "new environment"}); err != nil {
		t.Fatal(err)
	}
	const retries = 8
	results := make(chan hooks.Response, retries)
	for i := 0; i < retries; i++ {
		go func() {
			check := Request{Action: "go test ./...", Kind: "CMD", Files: []string{"a.go"}, Observed: true, Host: "claude", EventID: randomID()}
			d, err := s.check(ctx, a, check)
			if err != nil {
				t.Error(err)
			}
			results <- d
		}()
	}
	allows := 0
	for i := 0; i < retries; i++ {
		switch d := <-results; d.Decision {
		case hooks.Allow:
			if d.Degraded {
				t.Error("unexpected degraded result")
			}
			allows++
		case hooks.HardBlock:
		default:
			t.Error(d)
		}
	}
	if allows != 1 {
		t.Fatalf("one-time override allowed %d actions", allows)
	}
	tool(a, "pre", "next", nil, hooks.HardBlock, "a.go")
	tool(a, "pre", "3", nil, hooks.SoftWarn)
	tool(a, "pre", "4", nil, hooks.SoftWarn, "b.go")
	tool(b, "pre", "5", nil, hooks.Allow, "a.go")
	write("a.go", "changed")
	tool(a, "pre", "6", nil, hooks.Allow, "a.go")
	write("a.go", "a")
	tool(a, "pre", "7", nil, hooks.HardBlock, "a.go")
	var n int
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM action_attempts").Scan(&n); err != nil || n != 1 {
		t.Fatalf("attempts=%d, %v", n, err)
	}
	tool(a, "pre", "8", nil, hooks.HardBlock, "a.go")
	tool(a, "failure", "8", &fail, hooks.Allow, "a.go")
	tool(a, "post", "9", &pass, hooks.Allow, "a.go")
	tool(a, "pre", "10", nil, hooks.SoftWarn)
	if _, err := s.Merge(ctx, p.ID, a.Branch); err == nil {
		t.Fatal("merged an active session")
	}
	child.LeaseID = "child"
	if err := s.EndRun(ctx, a, child, "child"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Merge(ctx, p.ID, a.Branch); err != nil {
		t.Fatal(err)
	}
	tool(b, "pre", "11", nil, hooks.Allow, "a.go")
	begin(input, "second")
	input.LeaseID = "first"
	if err := s.EndRun(ctx, root, input, "first"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM agent_sessions WHERE branch=$1 AND ended_at IS NULL`, root.Branch).Scan(&n); err != nil || n != 1 {
		t.Fatalf("stale end: %d %v", n, err)
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM event_log WHERE branch=$1 AND event_type='session_start'`, root.Branch).Scan(&n); err != nil || n != 2 {
		t.Fatalf("start events=%d %v", n, err)
	}
}

func TestRunExpiryAndRecovery(t *testing.T) {
	ctx, s, p := fixture(t)
	a := AgentEvent{Host: "claude", Phase: "start", Event: integration.Event{CWD: p.Root, SessionID: "s", RunID: "s"}}
	run, err := s.BeginRun(ctx, p, a, "old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE agent_sessions SET expires_at=now()-interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	if err := s.ExpireRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RenewRun(ctx, run, "old", 0); ok || err != nil {
		t.Fatal("renewed expired lease", err)
	}
	restarted := New(s.DB)
	next, err := restarted.BeginRun(ctx, p, a, "next")
	if err != nil || next.Branch != run.Branch {
		t.Fatal("restart", err)
	}
	a.LeaseID = "next"
	if err := restarted.EndRun(ctx, next, a, "next"); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Drop(ctx, p.ID, run.Branch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginRun(ctx, p, a, "again"); err == nil {
		t.Fatal("reopened dropped branch")
	}
}

func TestUnknownEndDoesNotCloseActiveSession(t *testing.T) {
	ctx, s, p := fixture(t)
	a := AgentEvent{Host: "claude", Phase: "start", Event: integration.Event{CWD: p.Root, SessionID: "s", RunID: "s"}}
	run, err := s.BeginRun(ctx, p, a, "lease")
	if err != nil {
		t.Fatal(err)
	}
	unknown := a
	unknown.Phase = "end"
	unknown.Event.SessionID = "other"
	unknown.Event.RunID = "other"
	if err := s.EndRun(ctx, run, unknown, ""); err != nil {
		t.Fatal(err)
	}
	var active int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM agent_sessions WHERE branch=$1 AND ended_at IS NULL`, run.Branch).Scan(&active); err != nil || active != 1 {
		t.Fatalf("active sessions=%d, %v", active, err)
	}
}

func TestTypedFailureWithoutExitCreatesReceipt(t *testing.T) {
	ctx, s, p := fixture(t)
	a := AgentEvent{Host: "claude", Phase: "start", Event: integration.Event{CWD: p.Root, SessionID: "typed", RunID: "typed"}}
	run, err := s.BeginRun(ctx, p, a, "lease")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(p.Root, "typed.go")
	if err := os.WriteFile(file, []byte("package typed\nfunc F() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pre := a
	pre.Phase = "pre"
	pre.Event.ToolName = "Bash"
	pre.Event.Action = "go test ./..."
	pre.Event.ToolID = "typed-tool"
	pre.Event.Files = []string{"typed.go"}
	if got, err := s.AgentTool(ctx, run, pre); err != nil || got.Decision != hooks.Allow {
		t.Fatal(got, err)
	}
	failure := pre
	failure.Phase = "failure"
	failure.Event.Failed = true
	failure.Event.Evidence = "host reported test failure"
	if got, err := s.AgentTool(ctx, run, failure); err != nil || got.Decision != hooks.Allow {
		t.Fatal(got, err)
	}
	if got, err := s.AgentTool(ctx, run, pre); err != nil || got.Decision == hooks.Allow {
		t.Fatal(got, err)
	}
}

func TestUnstableDependencyCannotBlock(t *testing.T) {
	ctx, s, p := fixture(t)
	input := AgentEvent{Host: "pi", Phase: "pre", Event: integration.Event{CWD: p.Root, SessionID: "s", RunID: "s", ToolName: "bash", ToolID: "1", Action: "go build .", Files: []string{"target.go"}}}
	run, err := s.BeginRun(ctx, p, input, "l")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(p.Root, "target.go")
	for _, step := range []struct {
		phase, id, contents string
		want                hooks.Decision
	}{{"pre", "1", "before", hooks.Allow}, {"post", "1", "after", hooks.Allow}, {"pre", "2", "after", hooks.SoftWarn}} {
		if err := os.WriteFile(file, []byte(step.contents), 0600); err != nil {
			t.Fatal(err)
		}
		input.Phase = step.phase
		input.Event.ToolID = step.id
		input.Event.ExitCode = nil
		if step.phase == "post" {
			code := 1
			input.Event.ExitCode = &code
		}
		d, err := s.AgentTool(ctx, run, input)
		if err != nil || d.Decision != step.want {
			t.Fatalf("%s: %+v %v", step.phase, d, err)
		}
	}
}
