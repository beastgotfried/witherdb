package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/integration"
	"github.com/beastgotfried/witherdb/internal/piscope"
)

const piA = "pytest -q -p no:cacheprovider test_total.py"
const piB = "pytest -p no:cacheprovider -q test_total.py"

func piRun(t *testing.T, ctx context.Context, s *Service, p Project, id string) (Project, AgentEvent) {
	t.Helper()
	a := AgentEvent{Environment: strings.Repeat("a", 64), Host: "pi", Phase: "start", Event: integration.Event{CWD: p.Root, SessionID: id, RunID: id, ToolName: "bash", Action: piA}}
	run, err := s.BeginRun(ctx, p, a, "lease-"+id)
	if err != nil {
		t.Fatal(err)
	}
	return run, a
}

func piCall(ctx context.Context, s *Service, p Project, a AgentEvent, phase, id string) (hooks.Response, error) {
	a.Event.ToolID = id
	a.Phase = phase
	code := 0
	if phase == "failure" {
		code = 1
		a.Event.Failed = true
		a.Event.FailureClass = "assertion"
		a.Event.Evidence = "host reported exit code 1"
	}
	if phase != "pre" {
		a.Event.ExitCode = &code
	}
	return s.AgentTool(ctx, p, a)
}

func TestPiNativeRetry(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local snapshot support")
	}
	ctx, s, p := fixture(t)
	dep := filepath.Join(p.Root, "dependency.txt")
	write := func(v string) {
		if err := os.WriteFile(dep, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("41")
	if err := os.WriteFile(filepath.Join(p.Root, "test_total.py"), []byte("assert int(open('dependency.txt').read()) == 42"), 0600); err != nil {
		t.Fatal(err)
	}
	one, a := piRun(t, ctx, s, p, "one")
	two, b := piRun(t, ctx, s, p, "two")
	call := func(run Project, ev AgentEvent, phase, id string, want hooks.Decision) hooks.Response {
		t.Helper()
		d, err := piCall(ctx, s, run, ev, phase, id)
		if err != nil || d.Degraded || d.Decision != want {
			t.Fatalf("%s %s: %+v %v want %v", phase, id, d, err, want)
		}
		return d
	}
	call(one, a, "pre", "1", hooks.Allow)
	fail := call(one, a, "failure", "1", hooks.Allow)
	if !strings.Contains(fail.Reason, "assertion") {
		t.Errorf("no model feedback %+v", fail)
	}
	call(one, a, "failure", "1", hooks.Allow)
	denied := call(one, a, "pre", "2", hooks.HardBlock)
	if denied.ReceiptID == "" {
		t.Fatal("no receipt")
	}
	if _, err := s.Call(ctx, one, "put", Request{Key: "note", Text: "privatebranchdata"}); err != nil {
		t.Fatal(err)
	}
	hits, _ := s.CacheStats()
	b.Event.Action = piB
	other := call(two, b, "pre", "3", hooks.HardBlock)
	if other.ReceiptID != denied.ReceiptID || strings.Contains(other.Reason+other.Evidence, "privatebranchdata") {
		t.Fatal(other)
	}
	if now, _ := s.CacheStats(); now <= hits {
		t.Fatal("missed shared cache after unrelated write")
	}
	for _, run := range []Project{one, two} {
		v, err := s.Call(ctx, run, "query", Request{Query: "pytest assertion test_total"})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(v.(Results).Matches); run == one && n != 1 || run == two && n != 0 {
			t.Fatal("private search", v)
		}
	}
	alt := b
	alt.Environment = strings.Repeat("c", 64)
	call(two, alt, "pre", "alt", hooks.Allow)
	call(two, alt, "failure", "alt", hooks.Allow)
	call(two, alt, "pre", "alt-repeat", hooks.HardBlock)
	call(one, a, "pre", "original-again", hooks.HardBlock)
	if _, err := s.Call(ctx, two, "override", Request{ReceiptID: denied.ReceiptID, Override: "independent check"}); err != nil {
		t.Fatal(err)
	}
	call(two, b, "pre", "4", hooks.Allow)
	call(two, b, "failure", "4", hooks.Allow)
	call(two, b, "pre", "5", hooks.HardBlock)
	write("42")
	call(two, b, "pre", "6", hooks.Allow)
	call(two, b, "post", "6", hooks.Allow)
	call(one, a, "pre", "7", hooks.Allow)
	call(one, a, "post", "7", hooks.Allow)
	if rows, err := s.Call(ctx, one, "receipts", Request{}); err != nil || fmt.Sprint(rows) != "[]" {
		t.Fatal("receipt unresolved", rows, err)
	}
}

func TestCompilerOutcomeCannotCertifyUnsupportedFailures(t *testing.T) {
	for _, tc := range []struct {
		command, class string
		code           int
		strong         bool
	}{
		{"go build ./...", "compile", 1, true}, {"go build ./...", "assertion", 1, false},
		{"go test -json ./...", "assertion", 1, false}, {"go test -json ./...", "compile", 124, false},
		{"tsc --noEmit", "compile", 2, true}, {"tsc --noEmit", "lint", 2, false},
		{"python3 -m py_compile main.py", "compile", 1, true}, {"pytest", "compile", 1, false},
		{"gofmt -w a.go", "compile", 2, false}, {"yarn test", "compile", 1, false},
	} {
		q := Request{ExitCode: &tc.code, Failed: true, pi: &piEvidence{plan: piscope.Analyze(tc.command), class: tc.class}}
		if q.strongPiFailure() != tc.strong {
			t.Errorf("%+v", tc)
		}
		q.succeeded = true
		if q.strongPiFailure() {
			t.Fatal("contradictory status authorized", tc)
		}
	}
}

func TestPiReleaseAfterCompilerStateChanges(t *testing.T) {
	ctx, s, p := fixture(t)
	run, a := piRun(t, ctx, s, p, "mutating")
	a.Event.Action = "python3 -I -S -m py_compile app.py"
	if err := os.WriteFile(filepath.Join(p.Root, "app.py"), []byte("bad("), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := piCall(ctx, s, run, a, "pre", "build"); err != nil {
		t.Fatal(err)
	}
	post := a
	post.Environment = strings.Repeat("c", 64)
	if _, err := piCall(ctx, s, run, post, "post", "build"); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if d, err := piCall(short, s, run, a, "pre", "retry"); err != nil || d.Degraded || d.Decision != hooks.Allow {
		t.Fatal("stale wait after changed inputs", d, err)
	}
}

func TestPiWeakEvidenceAndIdentity(t *testing.T) {
	ctx, s, p := fixture(t)
	run, a := piRun(t, ctx, s, p, "weak")
	for i, command := range []string{"python -m pytest", "make test", "go test ./... && echo done", "tsc --noEmit", "npm test", "curl https://example.invalid", "sleep 1", "pytest -q"} {
		a.Event.Action = command
		id := fmt.Sprint(i)
		if _, err := piCall(ctx, s, run, a, "pre", id); err != nil {
			t.Fatal(err)
		}
		failure := a
		failure.Phase = "failure"
		failure.Event.ToolID = id
		code := 1
		failure.Event.ExitCode = &code
		if _, err := s.AgentTool(ctx, run, failure); err != nil {
			t.Fatal(err)
		}
		d, err := piCall(ctx, s, run, a, "pre", id+"retry")
		want := hooks.SoftWarn
		if i == 5 || i == 6 {
			want = hooks.Allow
		}
		if err != nil || d.Decision != want {
			t.Errorf("%s: %+v %v want %v", command, d, err, want)
		}
	}
	a.Event.Action = piA
	if _, err := piCall(ctx, s, run, a, "failure", "missing"); err != nil {
		t.Fatal(err)
	}
	if d, err := piCall(ctx, s, run, a, "pre", "before"); err != nil || d.Decision == hooks.HardBlock {
		t.Fatal(d, err)
	}
	if err := os.WriteFile(filepath.Join(p.Root, "dep"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := piCall(ctx, s, run, a, "failure", "before"); err != nil {
		t.Fatal(err)
	}
	if d, err := piCall(ctx, s, run, a, "pre", "baseline"); err != nil || d.Decision == hooks.HardBlock {
		t.Fatal(d, err)
	}
	if _, err := piCall(ctx, s, run, a, "failure", "baseline"); err != nil {
		t.Fatal(err)
	}
	for i, env := range []string{"", strings.Repeat("b", 64)} {
		a.Environment = env
		if d, err := piCall(ctx, s, run, a, "pre", fmt.Sprint("env", i)); err != nil || d.Decision == hooks.HardBlock {
			t.Fatal(d, err)
		}
	}
}

func TestPiLeaseGeneration(t *testing.T) {
	ctx, s, p := fixture(t)
	a := AgentEvent{Host: "pi", Phase: "start", Event: integration.Event{CWD: p.Root, SessionID: "lifecycle", RunID: "lifecycle", PiStarted: 10}}
	run, err := s.BeginRun(ctx, p, a, "old")
	if err != nil {
		t.Fatal(err)
	}
	a.Phase = "end"
	a.LeaseID = "old"
	if err := s.EndRun(ctx, run, a, "old"); err != nil {
		t.Fatal(err)
	}
	a.Phase = "start"
	if _, err := s.BeginRun(ctx, p, a, "late"); err == nil {
		t.Fatal("reopened ended generation")
	}
	a.Event.PiStarted = 11
	if _, err := s.BeginRun(ctx, p, a, "new"); err != nil {
		t.Fatal(err)
	}
	a.Event.PiStarted = 10
	if _, err := s.BeginRun(ctx, p, a, "late"); err == nil {
		t.Fatal("stale generation replaced a live session")
	}
	a.Phase = "end"
	if err := s.EndRun(ctx, run, a, "old"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RenewRun(ctx, run, "new", 11); err != nil || !ok {
		t.Fatal("new lease lost", err)
	}
	a.LeaseID = "new"
	a.Event.PiStarted = 11
	if err := s.EndRun(ctx, run, a, "new"); err != nil {
		t.Fatal(err)
	}
	if conflicts, err := s.Merge(ctx, p.ID, run.Branch); err != nil || len(conflicts) != 0 {
		t.Fatal("immediate merge", conflicts, err)
	}
}

func TestPiFirstWave(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local snapshot support")
	}
	ctx, s, p := fixture(t)
	if err := os.WriteFile(filepath.Join(p.Root, "test_total.py"), []byte("def test_total():\n    assert 1 == 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const count = 20
	type caller struct {
		run Project
		e   AgentEvent
	}
	actors := make([]caller, count)
	for i := range actors {
		actors[i].run, actors[i].e = piRun(t, ctx, s, p, fmt.Sprintf("w%d", i))
	}
	type reply struct {
		index int
		d     hooks.Response
		err   error
	}
	answers := make(chan reply, count)
	start := make(chan struct{})
	for i, c := range actors {
		go func() { <-start; d, err := piCall(ctx, s, c.run, c.e, "pre", "first"); answers <- reply{i, d, err} }()
	}
	close(start)
	allowed := 0
	for i := 0; i < count; i++ {
		r := <-answers
		if r.err != nil || r.d.Degraded {
			t.Fatalf("%v: %+v", r.err, r.d)
		}
		if r.d.Decision == hooks.Allow {
			allowed++
			c := actors[r.index]
			time.Sleep(20 * time.Millisecond)
			if _, err := piCall(ctx, s, c.run, c.e, "failure", "first"); err != nil {
				t.Fatal(err)
			}
		} else if r.d.Decision != hooks.HardBlock {
			t.Fatal(r.d)
		}
	}
	if allowed != 1 {
		t.Fatalf("%d executions instead of 1", allowed)
	}
}
