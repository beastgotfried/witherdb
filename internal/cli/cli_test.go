package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/hooks"
)

type invocation struct {
	operation string
	request   map[string]any
}

func captureCall(t *testing.T, calls *[]invocation, result any) func(context.Context, string, json.RawMessage) (any, error) {
	t.Helper()
	var mu sync.Mutex
	return func(_ context.Context, operation string, raw json.RawMessage) (any, error) {
		var request map[string]any
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
		mu.Lock()
		*calls = append(*calls, invocation{operation, request})
		mu.Unlock()
		return result, nil
	}
}

func TestOperationRequests(t *testing.T) {
	t.Setenv("WITHERDB_BRANCH", "")
	cases := []struct {
		args      []string
		operation string
		fields    string
	}{
		{[]string{"branch", "list"}, "branches", `{}`},
		{[]string{"session", "list", "--limit", "3"}, "sessions", `{"limit":3}`},
		{[]string{"override", "abc", "--override-reason", "new service"}, "override", `{"receipt_id":"abc","override_reason":"new service"}`},
		{[]string{"branch", "fork", "task", "--branch", "parent", "--workflow", "work"}, "fork", `{"name":"task","branch":"parent","workflow":"work"}`},
		{[]string{"branch", "merge", "task", "--branch=parent"}, "merge", `{"name":"task","branch":"parent"}`},
		{[]string{"branch", "drop", "task"}, "drop", `{"name":"task"}`},
		{[]string{"branch", "diff", "task", "--branch", "parent"}, "diff", `{"name":"task","branch":"parent"}`},
		{[]string{"memory", "put", "key", "line one\nline two", "--kind", "INVARIANT", "--file", "primary.go", "--symbol", "pkg.F", "--file=secondary.go", "--symbol=pkg.G"}, "put", `{"key":"key","text":"line one\nline two","kind":"INVARIANT","files":["primary.go","secondary.go"],"symbols":["pkg.F","pkg.G"]}`},
		{[]string{"memory", "verify", "key"}, "verify", `{"key":"key","verified":true}`},
		{[]string{"memory", "list"}, "list", `{}`},
		{[]string{"query", "token failure", "--file", "a.go", "--symbol", "pkg.F", "--line", "2", "--column", "3", "--limit", "4", "--as-of", "0"}, "query", `{"query":"token failure","files":["a.go"],"symbols":["pkg.F"],"line":2,"column":3,"limit":4,"as_of":0}`},
		{[]string{"check", "edit code", "--file", "a.go", "--override-reason", "fixed dependency", "--kind", "EDIT"}, "check_action", `{"action":"edit code","files":["a.go"],"override_reason":"fixed dependency","kind":"EDIT"}`},
		{[]string{"record", "run test", "--exit-code", "0", "--file", "a.go", "--evidence", "passed", "--event-id", "evt", "--kind", "CMD", "--tool", "test"}, "record", `{"action":"run test","exit_code":0,"files":["a.go"],"evidence":"passed","event_id":"evt","kind":"CMD","tool":"test"}`},
		{[]string{"record", "run test", "--exit-code=1"}, "record", `{"action":"run test","exit_code":1}`},
		{[]string{"reject", "edit", "--evidence", "review rejected", "--file", "a.go"}, "reject", `{"action":"edit","evidence":"review rejected","files":["a.go"],"source":"reviewer"}`},
		{[]string{"feedback", "receipt", "helpful"}, "report_warn_outcome", `{"receipt_id":"receipt","outcome":"helpful"}`},
		{[]string{"stats"}, "stats", `{}`},
		{[]string{"events", "--limit", "10"}, "events", `{"limit":10}`},
		{[]string{"receipts"}, "receipts", `{}`},
		{[]string{"index", "sync"}, "index", `{}`},
		{[]string{"index", "scope", "a.go", "--line", "7", "--column", "2"}, "scope", `{"files":["a.go"],"line":7,"column":2}`},
		{[]string{"put", "key", "text"}, "put", `{"key":"key","text":"text"}`},
		{[]string{"fork", "child"}, "fork", `{"name":"child"}`},
		{[]string{"drop", "child"}, "drop", `{"name":"child"}`},
		{[]string{"merge", "child"}, "merge", `{"name":"child"}`},
		{[]string{"list"}, "list", `{}`},
		{[]string{"--branch", "task", "stats"}, "stats", `{"branch":"task"}`},
		{[]string{"--branch=task", "stats"}, "stats", `{"branch":"task"}`},
		{[]string{"query", "--", "--literal"}, "query", `{"query":"--literal"}`},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var calls []invocation
			var out bytes.Buffer
			response := hooks.Response{Decision: hooks.Allow}
			if err := Run(context.Background(), tc.args, nil, &out, captureCall(t, &calls, response)); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 || calls[0].operation != tc.operation {
				t.Fatalf("calls = %#v", calls)
			}
			want := map[string]any{"branch": "main"}
			if err := json.Unmarshal([]byte(tc.fields), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(calls[0].request, want) {
				t.Fatalf("request = %#v, want %#v", calls[0].request, want)
			}
			if out.String() != "{\"decision\":\"allow\"}\n" {
				t.Fatalf("stdout = %q", out.String())
			}
		})
	}
}

func TestBranchEnvironmentAndOverride(t *testing.T) {
	t.Setenv("WITHERDB_BRANCH", "environment")
	for _, args := range [][]string{{"stats"}, {"stats", "--branch", "explicit"}} {
		var calls []invocation
		if err := Run(context.Background(), args, nil, io.Discard, captureCall(t, &calls, nil)); err != nil {
			t.Fatal(err)
		}
		want := "environment"
		if len(args) > 1 {
			want = "explicit"
		}
		if calls[0].request["branch"] != want {
			t.Fatalf("branch = %v", calls[0].request["branch"])
		}
	}
}

func TestValidationBeforeCalling(t *testing.T) {
	cases := [][]string{
		{"unknown"}, {"branch", "unknown"}, {"query"}, {"stats", "extra"},
		{"query", "x", "--unknown", "x"}, {"query", "x", "-x"},
		{"query", "x", "--limit"}, {"query", "x", "--limit", "--file", "x"},
		{"query", "x", "--limit", "0"}, {"query", "x", "--limit", "-1"},
		{"query", "x", "--limit", "NaN"}, {"query", "x", "--limit", "999999999999999999999999"},
		{"query", "x", "--line", "0"}, {"query", "x", "--column", "1"},
		{"query", "x", "--line", "1", "--column", "0"}, {"query", "x", "--as-of", "-1"},
		{"query", "x", "--limit", "1", "--limit", "2"},
		{"query", " "}, {"query", "\xff"}, {"query", "a\x00b"},
		{"query", "x", "--file", ""}, {"query", "x", "--symbol", " "},
		{"stats", "--branch="}, {"--branch", "", "stats"}, {"--branch"},
		{"--branch", "one", "stats", "--branch", "two"},
		{"record", "x"}, {"record", "x", "--exit-code", "-1"}, {"record", "x", "--exit-code", "256"},
		{"record", "x", "--exit-code", "1", "--tool", "shell"},
		{"record", "x", "--exit-code", "1", "--verified", "true"},
		{"memory", "put", "k", "t", "--kind", "CMD"}, {"check", "x", "--kind", "EPISODE"},
		{"memory", "verify", "k", "--verified", "false"}, {"reject", "x"}, {"reject", "x", "--evidence", " "},
		{"exec"}, {"exec", "--"}, {"exec", "command"}, {"exec", "x", "--", "x"},
		{"exec", "--tool", "shell", "--", "x"}, {"exec", "--", ""}, {"exec", "--", "x", "\x00"},
	}
	for _, args := range cases {
		t.Run(fmt.Sprintf("%q", args), func(t *testing.T) {
			called := false
			call := func(context.Context, string, json.RawMessage) (any, error) {
				called = true
				return nil, nil
			}
			if err := Run(context.Background(), args, nil, io.Discard, call); err == nil {
				t.Fatal("expected validation error")
			}
			if called {
				t.Fatal("invalid request reached caller")
			}
		})
	}
}

func TestHelpDoesNotCall(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"branch"}, {"memory", "--help"}, {"index", "-h"}, {"query", "--help"}, {"memory", "put", "--help"}, {"exec", "--help"}} {
		var out bytes.Buffer
		if err := Run(context.Background(), args, nil, &out, nil); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.String(), "Usage: witherdb") {
			t.Fatalf("help = %q", out.String())
		}
	}
	for _, cmd := range commands {
		args := append(strings.Fields(cmd.name), "--help")
		var out bytes.Buffer
		if err := Run(context.Background(), args, nil, &out, nil); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), cmd.syntax) {
			t.Fatalf("help missing syntax %s", cmd.syntax)
		}
	}
	for _, name := range []string{"help", "init", "serve", "daemon", "mcp", "integration", "hook", "doctor", "migrate", "project add", "cleanup"} {
		if !strings.Contains(Usage(), name) {
			t.Errorf("global help missing %s", name)
		}
	}
}

func TestCheckDecisions(t *testing.T) {
	cases := []struct {
		name     string
		response any
		blocked  bool
		degraded bool
	}{
		{"allow", hooks.Response{Decision: hooks.Allow}, false, false},
		{"warn", hooks.Response{Decision: hooks.SoftWarn, Evidence: "failure"}, false, false},
		{"block struct", hooks.Response{Decision: hooks.HardBlock, ReceiptID: "r"}, true, false},
		{"block map", map[string]any{"decision": "hard_block"}, true, false},
		{"block raw", json.RawMessage(`{"decision":"hard_block"}`), true, false},
		{"uppercase", map[string]any{"decision": "HARD_BLOCK"}, false, true},
		{"unknown", map[string]any{"decision": "deny"}, false, true},
		{"degraded block", hooks.Response{Decision: hooks.HardBlock, Degraded: true}, false, true},
		{"duplicate", json.RawMessage(`{"decision":"allow","decision":"hard_block"}`), false, true},
		{"unexpected", json.RawMessage(`{"decision":"hard_block","invalid":true}`), false, true},
		{"nil", nil, false, true},
		{"wrong type", []string{"hard_block"}, false, true},
		{"bad decision", map[string]any{"decision": 1}, false, true},
		{"unserializable", make(chan int), false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []invocation
			var out bytes.Buffer
			err := Run(context.Background(), []string{"check", "action"}, nil, &out, captureCall(t, &calls, tc.response))
			if errors.Is(err, ErrBlocked) != tc.blocked || (err != nil && !tc.blocked) {
				t.Fatalf("error = %v", err)
			}
			var response hooks.Response
			if err := json.Unmarshal(out.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Degraded != tc.degraded {
				t.Fatalf("response = %#v", response)
			}
		})
	}
	for _, call := range []func(context.Context, string, json.RawMessage) (any, error){nil, func(context.Context, string, json.RawMessage) (any, error) { return nil, errors.New("unavailable") }} {
		var out bytes.Buffer
		if err := Run(context.Background(), []string{"check", "action"}, nil, &out, call); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "GATE_UNAVAILABLE") {
			t.Fatal(out.String())
		}
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestCallerAndOutputErrors(t *testing.T) {
	want := errors.New("database unavailable")
	call := func(context.Context, string, json.RawMessage) (any, error) { return nil, want }
	if err := Run(context.Background(), []string{"stats"}, nil, io.Discard, call); !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
	if err := Run(context.Background(), []string{"stats"}, nil, io.Discard, nil); err == nil {
		t.Fatal("nil caller accepted")
	}
	for _, args := range [][]string{{"--help"}, {"branch", "--help"}, {"check", "x"}, {"stats"}} {
		call := func(context.Context, string, json.RawMessage) (any, error) {
			return hooks.Response{Decision: hooks.Allow}, nil
		}
		if err := Run(context.Background(), args, nil, brokenWriter{}, call); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("%v: error = %v", args, err)
		}
	}
	call = func(context.Context, string, json.RawMessage) (any, error) {
		return hooks.Response{Decision: hooks.HardBlock}, nil
	}
	if err := Run(context.Background(), []string{"check", "x"}, nil, brokenWriter{}, call); !errors.Is(err, ErrBlocked) || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("blocked check write error = %v", err)
	}
}

func helperArgs(t *testing.T, code string, extra ...string) []string {
	t.Helper()
	t.Setenv("WITHERDB_CLI_TEST_HELPER", "1")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return append([]string{executable, "-test.run=^TestExecHelperProcess$", "--", code}, extra...)
}

func TestExecHelperProcess(t *testing.T) {
	if os.Getenv("WITHERDB_CLI_TEST_HELPER") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg != "--" || i+1 >= len(os.Args) {
			continue
		}
		data, _ := io.ReadAll(os.Stdin)
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"args": os.Args[i+2:], "stdin": string(data)})
		_, _ = fmt.Fprint(os.Stderr, "helper stderr\n")
		if os.Args[i+1] == "signal" {
			process, _ := os.FindProcess(os.Getpid())
			_ = process.Signal(os.Kill)
			os.Exit(98)
		}
		if os.Args[i+1] == "wait" {
			time.Sleep(time.Minute)
			os.Exit(98)
		}
		if os.Args[i+1] == "7" {
			os.Exit(7)
		}
		os.Exit(0)
	}
	os.Exit(99)
}

func captureStderr(t *testing.T) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = file
	t.Cleanup(func() {
		os.Stderr = previous
		_ = file.Close()
	})
	return file
}

func readStderr(t *testing.T, file *os.File) string {
	t.Helper()
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestExecPreservesArgumentsStreamsAndExitCode(t *testing.T) {
	for _, exit := range []string{"0", "7"} {
		t.Run(exit, func(t *testing.T) {
			stderr := captureStderr(t)
			extra := []string{"one arg", "", "$HOME", "$(never run)", ";", "--branch", "child branch", "--help"}
			argv := helperArgs(t, exit, extra...)
			args := append([]string{"exec", "--branch", "task", "--file", "first.go", "--file", "second.go", "--tool", "test", "--override-reason", "dependency changed", "--"}, argv...)
			var calls []invocation
			var out bytes.Buffer
			err := Run(context.Background(), args, strings.NewReader("input data"), &out, captureCall(t, &calls, hooks.Response{Decision: hooks.Allow}))
			var exitError *ExitError
			if exit == "7" {
				if !errors.As(err, &exitError) || exitError.Code != 7 {
					t.Fatalf("error = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Args  []string `json:"args"`
				Stdin string   `json:"stdin"`
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("stdout %q: %v", out.String(), err)
			}
			if !reflect.DeepEqual(got.Args, extra) || got.Stdin != "input data" {
				t.Fatalf("child received %#v", got)
			}
			if got := readStderr(t, stderr); got != "helper stderr\n" {
				t.Fatalf("stderr = %q", got)
			}
			if len(calls) != 2 || calls[0].operation != "check_action" || calls[1].operation != "record" {
				t.Fatalf("calls = %#v", calls)
			}
			action, _ := json.Marshal(argv)
			for _, call := range calls {
				if call.request["action"] != string(action) || call.request["kind"] != "CMD" || call.request["branch"] != "task" || call.request["tool"] != "test" || call.request["source"] != "exec" {
					t.Fatalf("request = %#v", call.request)
				}
				if !reflect.DeepEqual(call.request["files"], []any{"first.go", "second.go"}) {
					t.Fatalf("files = %#v", call.request["files"])
				}
				if _, ok := call.request["verified"]; ok {
					t.Fatal("exec must not manually verify results")
				}
			}
			if calls[0].request["override_reason"] != "dependency changed" {
				t.Fatal("missing override")
			}
			if _, ok := calls[1].request["override_reason"]; ok {
				t.Fatal("one-shot override copied to record")
			}
			wantCode := float64(0)
			if exit == "7" {
				wantCode = 7
			}
			if calls[1].request["exit_code"] != wantCode {
				t.Fatalf("exit_code = %v", calls[1].request["exit_code"])
			}
		})
	}
}

func TestExecBlockDoesNotRunOrRecord(t *testing.T) {
	stderr := captureStderr(t)
	argv := helperArgs(t, "0")
	args := append([]string{"exec", "--"}, argv...)
	var calls []invocation
	var out bytes.Buffer
	err := Run(context.Background(), args, nil, &out, captureCall(t, &calls, hooks.Response{Decision: hooks.HardBlock, ReceiptID: "r", Evidence: "failed before"}))
	if !errors.Is(err, ErrBlocked) || out.Len() != 0 || len(calls) != 1 {
		t.Fatalf("error = %v, stdout = %q, calls = %#v", err, out.String(), calls)
	}
	if got := readStderr(t, stderr); !strings.Contains(got, `"decision":"hard_block"`) || strings.Contains(got, argv[0]) {
		t.Fatalf("stderr = %q", got)
	}
}

func TestExecFailOpenAndRecordFailures(t *testing.T) {
	for _, failure := range []string{"error", "warn", "malformed", "nil caller", "record failure", "timeout"} {
		t.Run(failure, func(t *testing.T) {
			stderr := captureStderr(t)
			argv := helperArgs(t, "0")
			args := append([]string{"exec", "--"}, argv...)
			var calls []invocation
			baseCall := captureCall(t, &calls, hooks.Response{Decision: hooks.Allow})
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			call := func(ctx context.Context, operation string, raw json.RawMessage) (any, error) {
				result, err := baseCall(ctx, operation, raw)
				if operation == "check_action" {
					switch failure {
					case "error":
						return nil, errors.New("secret raw command must not appear in stderr")
					case "warn":
						return hooks.Response{Decision: hooks.SoftWarn, Evidence: "receipt"}, nil
					case "malformed":
						return map[string]any{"decision": false}, nil
					case "timeout":
						<-release
						return hooks.Response{Decision: hooks.HardBlock}, nil
					}
				}
				if failure == "record failure" && operation == "record" {
					return nil, errors.New("unavailable")
				}
				return result, err
			}
			if failure == "nil caller" {
				call = nil
			}
			var out bytes.Buffer
			started := time.Now()
			if err := Run(context.Background(), args, nil, &out, call); err != nil {
				t.Fatal(err)
			}
			if failure == "timeout" && time.Since(started) > 5*time.Second {
				t.Fatal("gate did not enforce a bounded wait")
			}
			if out.Len() == 0 {
				t.Fatal("child did not execute")
			}
			if failure != "nil caller" {
				if len(calls) != 2 || calls[1].operation != "record" {
					t.Fatalf("calls = %#v", calls)
				}
				if _, ok := calls[0].request["tool"]; ok {
					t.Fatal("arbitrary command classified as a trusted tool")
				}
			}
			if got := readStderr(t, stderr); strings.Contains(got, argv[0]) || strings.Contains(got, "secret raw command") {
				t.Fatalf("raw command leaked: %q", got)
			}
		})
	}
}

func TestExecSpawnFailureDoesNotRecordOrEchoArguments(t *testing.T) {
	stderr := captureStderr(t)
	var calls []invocation
	args := []string{"exec", "--", t.TempDir() + "/missing", "sensitive argument"}
	err := Run(context.Background(), args, nil, io.Discard, captureCall(t, &calls, hooks.Response{Decision: hooks.Allow}))
	if err == nil || len(calls) != 1 {
		t.Fatalf("error = %v, calls = %#v", err, calls)
	}
	if strings.Contains(err.Error()+readStderr(t, stderr), "sensitive argument") || strings.Contains(err.Error(), "missing") {
		t.Fatalf("command echoed: %v", err)
	}
}

func TestExecRecordingDoesNotReplaceChildFailure(t *testing.T) {
	for _, mode := range []string{"error", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			stderr := captureStderr(t)
			args := append([]string{"exec", "--"}, helperArgs(t, "7")...)
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			call := func(_ context.Context, operation string, _ json.RawMessage) (any, error) {
				if operation == "check_action" {
					return hooks.Response{Decision: hooks.Allow}, nil
				}
				if mode == "timeout" {
					<-release
				}
				return nil, errors.New("record unavailable")
			}
			var childExit *ExitError
			if err := Run(context.Background(), args, nil, io.Discard, call); !errors.As(err, &childExit) || childExit.Code != 7 {
				t.Fatalf("error = %v", err)
			}
			if !strings.Contains(readStderr(t, stderr), "result recording unavailable") {
				t.Fatal("record failure not reported")
			}
		})
	}
}

func TestExecSignalStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix signal status")
	}
	captureStderr(t)
	args := append([]string{"exec", "--"}, helperArgs(t, "signal")...)
	var calls []invocation
	err := Run(context.Background(), args, nil, io.Discard, captureCall(t, &calls, hooks.Response{Decision: hooks.Allow}))
	var childExit *ExitError
	if !errors.As(err, &childExit) || childExit.Code != 137 {
		t.Fatalf("error = %v", err)
	}
	if len(calls) != 2 || calls[1].request["exit_code"] != float64(137) {
		t.Fatalf("calls = %#v", calls)
	}
}

type notifyWriter struct {
	started chan struct{}
	once    sync.Once
}

func (w *notifyWriter) Write(data []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	return len(data), nil
}

func TestExecCancellationStillRecords(t *testing.T) {
	captureStderr(t)
	args := append([]string{"exec", "--"}, helperArgs(t, "wait")...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &notifyWriter{started: make(chan struct{})}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-out.started:
			cancel()
		case <-stop:
		}
	}()
	var calls []invocation
	baseCall := captureCall(t, &calls, hooks.Response{Decision: hooks.Allow})
	call := func(ctx context.Context, operation string, raw json.RawMessage) (any, error) {
		if operation == "record" {
			if ctx.Err() != nil {
				return nil, errors.New("record inherited cancelled context")
			}
			if _, ok := ctx.Deadline(); !ok {
				return nil, errors.New("record has no deadline")
			}
		}
		return baseCall(ctx, operation, raw)
	}
	var childExit *ExitError
	if err := Run(ctx, args, nil, out, call); !errors.As(err, &childExit) || childExit.Code == 0 {
		t.Fatalf("error = %v", err)
	}
	if len(calls) != 2 || calls[1].operation != "record" || calls[1].request["exit_code"] != float64(childExit.Code) {
		t.Fatalf("calls = %#v", calls)
	}
}

func TestCancelledExecDoesNotStartOrCall(t *testing.T) {
	captureStderr(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	args := append([]string{"exec", "--"}, helperArgs(t, "0")...)
	var calls []invocation
	var out bytes.Buffer
	err := Run(ctx, args, nil, &out, captureCall(t, &calls, hooks.Response{Decision: hooks.Allow}))
	if !errors.Is(err, context.Canceled) || len(calls) != 0 || out.Len() != 0 {
		t.Fatalf("error = %v, calls = %#v, output = %q", err, calls, out.String())
	}
}
