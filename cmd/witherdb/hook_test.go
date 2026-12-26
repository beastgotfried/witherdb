package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/postgres"
)

func compiledFixture(t *testing.T) (context.Context, *sql.DB, string, string, string, []string) {
	t.Helper()
	raw := os.Getenv("WITHERDB_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set WITHERDB_TEST_DATABASE_URL for isolated runtime tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	admin, err := postgres.Open(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := fmt.Sprintf("runtime_test_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	params := u.Query()
	params.Set("search_path", schema)
	u.RawQuery = params.Encode()
	dir, project := t.TempDir(), t.TempDir()
	binary := filepath.Join(dir, "witherdb")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if b, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %s %v", b, err)
	}
	env := append(os.Environ(), "WITHERDB_DATABASE_URL="+u.String(), "WITHERDB_RUNTIME_DIR="+filepath.Join(dir, "runtime"), "WITHERDB_RETENTION_DAYS=", "WITHERDB_BRANCH=main", "WITHERDB_SESSION_ID=", "WITHERDB_HOST=", "WITHERDB_RUN_ID=")
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stop := exec.CommandContext(c, binary, "daemon", "stop")
		stop.Env = env
		if err := stop.Run(); err != nil {
			t.Error(err)
		}
	})
	return ctx, admin, schema, project, binary, env
}

func TestCompiledHooksAndExec(t *testing.T) {
	ctx, admin, schema, project, binary, env := compiledFixture(t)
	invoke := func(status int, stdin string, argv ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, argv...)
		cmd.Dir = project
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status {
			t.Fatalf("%s: %v, %s", argv[0], err, stderr.String())
		}
		return stdout.String()
	}
	invoke(0, "", "migrate")
	invoke(0, "", "project", "add")
	file := filepath.Join(project, "input.go")
	write := func(contents string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("package test\nfunc Start() {}\n")
	call := func(phase, id string, code any) string {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"session_id": "s", "cwd": project, "tool_use_id": id, "tool_name": "Bash", "tool_input": map[string]any{"command": "go test ./...", "files": []string{"input.go"}}, "tool_response": map[string]any{"exit_code": code, "error": "TS2345 privateperson@example.org at /home/privatelogin/src/input.go:42"}})
		return invoke(0, string(data), "hook", "claude", phase)
	}
	if !strings.Contains(call("pre", "unavailable", nil), "GATE_UNAVAILABLE") {
		t.Fatal("no daemon must allow")
	}
	startResult := call("start", "", nil)
	firstResult := call("pre", "first", nil)
	if !strings.Contains(startResult, `"lease_id"`) || !strings.Contains(firstResult, `"lease_id"`) {
		t.Logf("start=%s first=%s", startResult, firstResult)
		t.Fatal("registration or first check failed")
	}
	call("post", "first", 1)
	call("post", "first", 1)
	denial := call("pre", "second", nil)
	if !strings.Contains(denial, `"permissionDecision":"deny"`) || !strings.Contains(denial, "TS2345 [EMAIL] at [HOME]/src/input.go:42") || strings.Contains(denial, "privateperson") {
		t.Fatal("missing denial or private data in response", denial)
	}
	stats := invoke(0, "", "daemon", "stats")
	if !strings.Contains(stats, `"hard_blocks":1`) || !strings.Contains(stats, `"observed":2`) {
		t.Fatal(stats)
	}
	sessions := invoke(0, "", "session", "list")
	var runs []struct{ Branch string }
	if json.Unmarshal([]byte(sessions), &runs) != nil || len(runs) != 1 || runs[0].Branch == "" {
		t.Fatal(sessions)
	}
	env = append(env, "WITHERDB_HOST=claude", "WITHERDB_SESSION_ID=s", "WITHERDB_RUN_ID=")
	result := invoke(0, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wither_stats","arguments":{}}}`, "mcp")
	if !strings.Contains(result, runs[0].Branch) {
		t.Fatalf("MCP missed host branch: %s", result)
	}
	env = env[:len(env)-3]
	invoke(0, "", "daemon", "stop")
	invoke(0, "", "daemon", "start")
	if !strings.Contains(call("pre", "retry", nil), `"permissionDecision":"deny"`) {
		t.Fatal("receipt lost on restart")
	}
	write("package test\nfunc Changed() {}\n")
	if !strings.Contains(call("pre", "changed", nil), `"lease_id"`) {
		t.Fatal("blocked changed code")
	}
	if strings.Contains(invoke(0, `{"session_id":"s","session_id":"bad"}`, "hook", "claude", "pre"), "deny") {
		t.Fatal("malformed request denied")
	}
	call("end", "", nil)
	invoke(0, "", "daemon", "stop")
	offline, _ := json.Marshal(map[string]any{"session_id": "queue", "cwd": project, "toolName": "bash", "toolCallId": "one", "input": map[string]string{"command": "make test"}, "isError": true, "structuredContent": map[string]int{"exit_code": 1}})
	for i := 0; i < 2; i++ {
		reply := invoke(0, string(offline), "hook", "pi", "failure")
		if !strings.Contains(reply, "observation queued") || strings.Contains(reply, "block") {
			t.Fatal(reply)
		}
	}
	invoke(0, "", "daemon", "start")
	deadline := time.Now().Add(8 * time.Second)
	for {
		stats = invoke(0, "", "daemon", "stats")
		if strings.Contains(stats, `"pi_replayed":1`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing replay", stats)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var recovered int
	if err := admin.QueryRowContext(ctx, "SELECT count(*) FROM "+schema+".event_log WHERE host='pi' AND event_type='tool_result' AND payload->>'replayed'='true'").Scan(&recovered); err != nil || recovered != 1 {
		t.Fatal(recovered, err)
	}
	pi := func(phase, id string) string {
		data, _ := json.Marshal(map[string]any{"session_id": "shell-change", "cwd": project, "toolName": "bash", "toolCallId": id, "input": map[string]string{"command": "make test"}, "isError": phase == "failure"})
		return invoke(0, string(data), "hook", "pi", phase)
	}
	if !strings.Contains(pi("start", ""), "lease_id") {
		t.Fatal("Pi did not start")
	}
	waitForSymbol := func(symbol string) {
		t.Helper()
		until := time.Now().Add(6 * time.Second)
		for {
			scope := invoke(0, "", "index", "scope", "input.go", "--line", "2")
			if strings.Contains(scope, "input.go:"+symbol) {
				break
			}
			if time.Now().After(until) {
				t.Fatalf("missing automatic index refresh for %s: %s", symbol, scope)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	waitForSymbol("Changed")
	write("package test\nfunc ShellChange() {}\n")
	if !strings.Contains(pi("failure", "write-before-error"), "lease_id") {
		t.Fatal("Pi did not record result")
	}
	waitForSymbol("ShellChange")
	latest := invoke(0, "", "index", "history", "--limit", "1")
	if !strings.Contains(latest, `"modified":1`) || strings.Contains(latest, "input.go") {
		t.Fatal(latest)
	}
	var atResult, atRefresh int
	if err := admin.QueryRowContext(ctx, "SELECT (payload->>'index_generation')::integer,(SELECT max(generation) FROM "+schema+".code_revisions) FROM "+schema+".event_log WHERE host='pi' AND event_type='tool_result' AND session_id='shell-change'").Scan(&atResult, &atRefresh); err != nil || atResult >= atRefresh {
		t.Fatal("missing history link", atResult, atRefresh, err)
	}
	env = append(env, "WITHERDB_HOST=pi", "WITHERDB_SESSION_ID=shell-change")
	history := invoke(0, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"wither_index_history","arguments":{"limit":1}}}`, "mcp")
	env = env[:len(env)-2]
	if !strings.Contains(history, "path_id") || strings.Contains(history, "input.go") {
		t.Fatal(history)
	}
	if runtime.GOOS == "windows" {
		return
	}
	script := `echo executed >> marker; exit 7`
	invoke(7, "", "exec", "--file", "input.go", "--tool", "test", "--", "sh", "-c", script)
	invoke(2, "", "exec", "--file", "input.go", "--tool", "test", "--", "sh", "-c", script)
	invoke(7, "", "exec", "--file", "input.go", "--tool", "test", "--override-reason", "retry once", "--", "sh", "-c", script)
	invoke(2, "", "exec", "--file", "input.go", "--tool", "test", "--", "sh", "-c", script)
	env = append(env, "WITHERDB_DATABASE_URL=postgres://127.0.0.1:1/unreachable?sslmode=disable")
	invoke(7, "", "exec", "--file", "input.go", "--tool", "test", "--", "sh", "-c", script)
	if b, err := os.ReadFile(filepath.Join(project, "marker")); err != nil || string(b) != strings.Repeat("executed\n", 3) {
		t.Fatalf("child executions: %q, %v", b, err)
	}
}
