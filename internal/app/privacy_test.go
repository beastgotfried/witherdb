package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/integration"
	"github.com/beastgotfried/witherdb/internal/postgres"
)

func TestProjectOutputMasksPrivateDirectories(t *testing.T) {
	p := Project{ID: "project", Root: "/home/privatelogin/app", Repo: "/home/privatelogin/app/.git", Dir: ".", Branch: "main"}
	data, err := json.Marshal(p)
	if err != nil || strings.Contains(string(data), "privatelogin") || !strings.Contains(string(data), "[HOME]/app") {
		t.Fatal(string(data), err)
	}
	if p.Root != "/home/privatelogin/app" {
		t.Fatal("changed the local path")
	}
}

func TestPrivateWorktree(t *testing.T) {
	ctx, s, _ := fixture(t)
	root := filepath.Join(t.TempDir(), "Users", "privatelogin", "demo")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	p, err := Locate(ctx, root, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Register(ctx, s.DB); err != nil {
		t.Fatal(err)
	}
	if err := p.Validate(ctx, s.DB); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"auth.go", "privateperson@example.org.go"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("package auth\nfunc Refresh() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := AgentEvent{Host: "pi", Phase: "start", Event: integration.Event{CWD: root, SessionID: "parent", RunID: "parent"}}
	run, err := s.BeginRun(ctx, p, a, "lease")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Call(ctx, p, "index", Request{}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Call(ctx, p, "scope", Request{Files: []string{"auth.go"}, Line: 2, Column: 7}); err != nil || !strings.Contains(fmt.Sprint(got), "Refresh") {
		t.Fatal(got, err)
	}
	a.Event.ToolName = "bash"
	a.Event.ToolID = "1"
	a.Event.Action = "go test"
	a.Event.Files = []string{"auth.go", "privateperson@example.org.go"}
	for _, phase := range []string{"pre", "failure", "pre"} {
		a.Phase = phase
		if got, err := s.AgentTool(ctx, run, a); err != nil || got.Decision == hooks.HardBlock {
			t.Fatal("unsafe dependency must not block", got, err)
		}
	}
	for _, table := range []string{"projects", "repositories", "worktrees", "agent_sessions", "event_log", "failure_receipts", "memory_versions", "code_files", "code_worktrees", "code_facts"} {
		var rows string
		if err := s.DB.QueryRowContext(ctx, "SELECT json_agg(t)::text FROM "+table+" t").Scan(&rows); err != nil {
			t.Fatal(table, err)
		}
		if strings.Contains(rows, "privatelogin") || strings.Contains(rows, "privateperson") {
			t.Errorf("private path in %s", table)
		}
	}
}

func TestHistoricalPIIIsMaskedOnRead(t *testing.T) {
	ctx, s, p := fixture(t)
	const oldText = "TS2345 legacyuser@example.invalid"
	if _, err := s.Fork(ctx, p.ID, "main", "private", ""); err != nil {
		t.Fatal(err)
	}
	p.Branch = "private"
	if _, err := s.Call(ctx, p, "put", Request{Key: "note", Text: "TS2345"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, "UPDATE memory_versions SET text=$1", oldText); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE event_log SET payload=jsonb_build_object('text',$1::text,'evidence',$1::text,'override_reason',$1::text,'reason',$1::text)`, oldText); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"list", "query", "events", "verify"} {
		v, err := s.Call(ctx, p, op, Request{Query: "TS2345", Key: "note"})
		if err != nil {
			t.Fatal(err)
		}
		result, err := json.Marshal(v)
		if err != nil || strings.Contains(string(result), "legacyuser") || !strings.Contains(string(result), "TS2345 [EMAIL]") {
			t.Error(op, string(result), err)
		}
	}
}

func TestHistoricalMetadataStaysPrivate(t *testing.T) {
	ctx, s, p := fixture(t)
	const email = "legacyuser@example.invalid"
	const name = email + ".go"
	if err := os.WriteFile(filepath.Join(p.Root, name), []byte("package auth"), 0600); err != nil {
		t.Fatal(err)
	}
	files, err := gate.Snapshot(ctx, p.Root, []string{name})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO memories(project_id,memory_key,id) VALUES ($1,'legacyuser@example.invalid','old')`,
		`UPDATE projects SET seq=1 WHERE id=$1`,
		`UPDATE branches SET head_seq=1 WHERE project_id=$1`,
		`INSERT INTO memory_versions(project_id,seq,branch,memory_key,kind,text,verified,files,symbols,source,document_length)
 VALUES($1,1,'main','legacyuser@example.invalid','EPISODE','E909',true,$2::jsonb,'["legacyuser@example.invalid"]','old',1)`,
		`INSERT INTO memory_postings(project_id,term,seq,frequency) VALUES ($1,'e909',1,1)`,
		`INSERT INTO event_log(project_id,branch,event_id,event_type,host,session_id,worktree_path,payload,retention)
 VALUES($1,'main','old','tool_result','test','s','tree',jsonb_build_object('dependencies',$2::jsonb,'symbols','["legacyuser@example.invalid"]'::jsonb),'protected')`,
	} {
		args := []any{p.ID}
		if strings.Contains(sql, "$2") {
			args = append(args, data)
		}
		if _, err := s.DB.ExecContext(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range []string{"list", "query", "events", "receipts"} {
		if op == "receipts" {
			if _, err := s.DB.ExecContext(ctx, "UPDATE memory_versions SET kind='FAILURE_RECEIPT'"); err != nil {
				t.Fatal(err)
			}
		}
		v, err := s.Call(ctx, p, op, Request{Query: "E909"})
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(v)
		if err != nil || strings.Contains(string(b), "legacyuser") || string(b) == "[]" {
			t.Error(op, string(b), err)
		}
		if op == "query" {
			ms := v.(Results).Matches
			if len(ms) != 1 || ms[0].Freshness != gate.Fresh {
				t.Error("redaction must follow freshness checks", ms)
			}
		}
	}
}

func TestPrivateEvidenceAndMemory(t *testing.T) {
	ctx, s, p := fixture(t)
	if err := os.WriteFile(filepath.Join(p.Root, "auth.go"), []byte("package auth\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a := AgentEvent{Host: "claude", Phase: "start", Event: integration.Event{CWD: p.Root, SessionID: "session", RunID: "session"}}
	run, err := s.BeginRun(ctx, p, a, "lease")
	if err != nil {
		t.Fatal(err)
	}
	call := func(op string, q Request) any {
		t.Helper()
		v, err := s.Call(ctx, run, op, q)
		if err != nil {
			t.Fatal(op, err)
		}
		return v
	}
	const raw = "TS2345 privateperson@example.invalid +1 202 555 0119 at /Users/privatelogin/src/auth.go:42 peer 192.0.2.45"
	const clean = "TS2345 [EMAIL] [PHONE] at [HOME]/src/auth.go:42 peer [IP]"
	a.Event.ToolName = "Bash"
	a.Event.ToolID = "1"
	a.Event.Action = "go test -run privateperson@example.invalid"
	a.Event.Files = []string{"auth.go"}
	a.Phase = "pre"
	if d, err := s.AgentTool(ctx, run, a); err != nil || d.Decision != hooks.Allow {
		t.Fatal(d, err)
	}
	a.Phase = "failure"
	a.Event.Evidence = raw
	fail := 1
	a.Event.ExitCode = &fail
	for i := 0; i < 2; i++ {
		if _, err := s.AgentTool(ctx, run, a); err != nil {
			t.Fatal(err)
		}
	}
	check := Request{Action: a.Event.Action, Files: a.Event.Files}
	d := call("check_action", check).(hooks.Response)
	if d.Decision != hooks.HardBlock || d.Evidence != clean {
		t.Fatal(d)
	}
	if other := call("check_action", Request{Action: "go test -run someoneelse@example.invalid", Files: a.Event.Files}).(hooks.Response); other.Decision != hooks.Allow {
		t.Fatal("redaction merged actions", other)
	}
	call("override", Request{ReceiptID: d.ReceiptID, Override: raw})
	check.Override = raw
	call("check_action", check)
	note := call("put", Request{Key: "diagnostic", Text: raw}).(postgres.Memory)
	if note.Text != clean {
		t.Fatal(note.Text)
	}
	call("verify", Request{Key: "diagnostic"})
	if got := call("query", Request{Query: "TS2345"}).(Results); len(got.Matches) != 2 {
		t.Fatal(got)
	}
	if got := call("query", Request{Query: "privateperson privatelogin"}).(Results); len(got.Matches) != 0 {
		t.Fatal(got)
	}
	for _, table := range []string{"event_log", "failure_receipts", "hook_overrides", "memory_versions", "memory_postings"} {
		var rows string
		if err := s.DB.QueryRowContext(ctx, "SELECT json_agg(t)::text FROM "+table+" t").Scan(&rows); err != nil {
			t.Fatal(table, err)
		}
		for _, value := range []string{"privateperson", "privatelogin", "192.0.2.45", "555 0119"} {
			if strings.Contains(rows, value) {
				t.Errorf("%s contains %s", table, value)
			}
		}
	}
	for _, q := range []Request{{Key: "privateperson@example.org", Text: "note"}, {Key: "key", Text: "password=unsafe"}, {Key: "key", Text: "note", Symbols: []string{"privateperson@example.org"}}} {
		if _, err := s.Call(ctx, run, "put", q); err == nil {
			t.Fatal("unsafe note accepted")
		}
	}
	if _, err := s.Call(ctx, run, "fork", Request{Name: "privateperson@example.org"}); err == nil {
		t.Fatal("unsafe branch accepted")
	}
	for _, op := range []string{"events", "list", "receipts"} {
		v, err := json.Marshal(call(op, Request{Limit: 100}))
		if err != nil || strings.Contains(string(v), "privateperson") {
			t.Fatal(op, err)
		}
	}
}
