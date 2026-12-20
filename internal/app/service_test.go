package app

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/postgres"
)

func fixture(t *testing.T) (context.Context, *Service, Project) {
	t.Helper()
	raw := os.Getenv("WITHERDB_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set WITHERDB_TEST_DATABASE_URL for PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	admin, err := postgres.Open(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "app_test_" + randomID()
	if _, err = admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.ExecContext(ctx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := postgres.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = postgres.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	p, err := Locate(ctx, t.TempDir(), "main")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Register(ctx, db); err != nil {
		t.Fatal(err)
	}
	return ctx, New(db), p
}

func TestWorkflow(t *testing.T) {
	ctx, s, p := fixture(t)
	call := func(op string, q Request) any {
		t.Helper()
		v, err := s.Call(ctx, p, op, q)
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		return v
	}
	write := func(content string) {
		if err := os.WriteFile(filepath.Join(p.Root, "token.go"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("package auth\nfunc RefreshToken() {}\n")
	call("index", Request{})
	call("fork", Request{Name: "a"})
	call("fork", Request{Name: "b"})
	note := Request{Branch: "a", Key: "contract", Text: "RefreshToken expiry", Files: []string{"token.go"}}
	call("put", note)
	if n := len(call("query", Request{Branch: "b", Query: "expiry"}).(Results).Matches); n != 0 {
		t.Fatal("sibling leak")
	}
	call("verify", Request{Branch: "a", Key: note.Key})
	fail, pass := 1, 0
	action := Request{Branch: "a", Action: "go test ./...", Files: note.Files, Evidence: "TS2345", Tool: "test", ExitCode: &fail, EventID: "e1"}
	if call("record", action).(Recorded).ReceiptID != "e1" || !call("record", action).(Recorded).Duplicate {
		t.Fatal("receipt replay")
	}
	mutated := action
	mutated.Action = "other"
	if _, err := s.Call(ctx, p, "record", mutated); err == nil {
		t.Fatal("accepted event collision")
	}
	decision := func(q Request, want hooks.Decision) {
		t.Helper()
		if d := call("check_action", q).(hooks.Response); d.Decision != want {
			t.Fatalf("want %q got %v", want, d)
		}
	}
	decision(action, hooks.HardBlock)
	action.Override = "audit retry"
	decision(action, hooks.Allow)
	action.Override = ""
	action.Branch = "main"
	decision(action, hooks.Allow)
	call("merge", Request{Name: "a"})
	decision(action, hooks.HardBlock)
	call("drop", Request{Name: "b"})
	call("report_warn_outcome", Request{ReceiptID: "e1", Outcome: "AVOIDED_FAILURE"})
	hits := call("query", Request{Query: "expiry", Files: note.Files, Line: 2, Column: 10}).(Results)
	if len(hits.Matches) != 1 || hits.Matches[0].Key != note.Key || !hits.Matches[0].Verified || hits.Scope != "AST" {
		t.Fatal(hits)
	}
	write("package auth\nfunc RefreshToken() {println()}\n")
	decision(action, hooks.Allow)
	if len(call("query", Request{Query: "expiry"}).(Results).Matches) != 0 {
		t.Fatal("expired note")
	}
	write("package auth\nfunc RefreshToken() {}\n")
	decision(action, hooks.HardBlock)
	action.EventID = "pass"
	action.ExitCode = &pass
	call("record", action)
	decision(action, hooks.Allow)
	events, _ := json.Marshal(call("events", Request{Branch: "a"}))
	if !strings.Contains(string(events), "audit retry") {
		t.Fatal("missing override audit")
	}
}

func TestObservationIsNotProof(t *testing.T) {
	ctx, s, p := fixture(t)
	for _, q := range []Request{{Action: "read", Failed: true, Tool: "read"}, {Action: "no result", Tool: "test"}} {
		v, err := s.Call(ctx, p, "record", q)
		if err != nil || v.(Recorded).ReceiptID != "" {
			t.Fatal(v, err)
		}
	}
	q := Request{Action: "test", Evidence: "Authorization: Bearer private"}
	if _, err := s.Call(ctx, p, "reject", q); err != nil {
		t.Fatal(err)
	}
	v, err := s.Call(ctx, p, "check_action", q)
	if err != nil || v.(hooks.Response).Decision != hooks.SoftWarn || v.(hooks.Response).Evidence != "[redacted]" {
		t.Fatal(v, err)
	}
}
