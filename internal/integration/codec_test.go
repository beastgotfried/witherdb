package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/beastgotfried/witherdb/internal/hooks"
)

func TestDecodeNativePayloads(t *testing.T) {
	tests := []struct {
		host, phase, payload, session, run, tool, action string
		failed                                           bool
		exit                                             *int
	}{
		{"claude", "pre", `{"session_id":"s","cwd":"/repo","tool_use_id":"t","tool_name":"Bash","tool_input":{"command":"go test ./..."}}`, "s", "s", "Bash", "go test ./...", false, nil},
		{"codex", "substart", `{"session_id":"parent","agent_id":"child","parent_id":"parent"}`, "parent", "child", "", "", false, nil},
		{"cursor", "failure", `{"conversation_id":"s","tool_name":"Shell","tool_input":{"command":"false"},"error":"tool execution failed"}`, "s", "s", "Shell", "false", true, nil},
		{"grok", "post", `{"sessionId":"g1","toolName":"Bash","toolInput":{"command":"false"},"toolResult":{"exitCode":1}}`, "g1", "g1", "Bash", "false", true, intPtr(1)},
		{"gemini", "post", `{"session_id":"g","tool_name":"run_shell_command","tool_input":{"command":"go test"},"tool_response":{"error":"process failed"}}`, "g", "g", "run_shell_command", "go test", true, nil},
		{"devin", "pre", `{"session_id":"d","prompt_id":"turn","tool_name":"exec","tool_input":{"command":"pwd"}}`, "d", "d", "exec", "pwd", false, nil},
		{"windsurf", "post", `{"trajectory_id":"w","execution_id":"turn","agent_action_name":"post_run_command","tool_info":{"command_line":"false","cwd":"/repo"}}`, "w", "w", "post_run_command", "false", false, nil},
		{"pi", "post", `{"session_id":"p","toolName":"bash","toolCallId":"t","input":{"command":"false"},"structuredContent":{"exit_code":3},"isError":true}`, "p", "p", "bash", "false", true, intPtr(3)},
		{"opencode", "post", `{"sessionID":"parent","runID":"child","parentID":"parent","callID":"c","tool":"bash","args":{"command":"false"},"metadata":{"exit":7}}`, "parent", "child", "bash", "false", true, intPtr(7)},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			got, err := Decode(tt.host, tt.phase, []byte(tt.payload))
			if err != nil {
				t.Fatal(err)
			}
			if got.SessionID != tt.session || got.RunID != tt.run || got.ToolName != tt.tool || got.Action != tt.action || got.Failed != tt.failed {
				t.Fatalf("unexpected event: %#v", got)
			}
			if (got.ExitCode == nil) != (tt.exit == nil) || (got.ExitCode != nil && *got.ExitCode != *tt.exit) {
				t.Fatalf("exit: %#v", got.ExitCode)
			}
			if tt.run == "child" && got.ParentID != "parent" {
				t.Fatalf("parent: %#v", got)
			}
		})
	}
}
func intPtr(n int) *int { return &n }

func TestCanonicalActionsAndExplicitPaths(t *testing.T) {
	a, err := Decode("claude", "pre", []byte(`{"tool_name":"Write","tool_input":{"file_path":"a.go","content":"hello","files":["b.go","a.go"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Decode("claude", "pre", []byte(`{"tool_input":{"files":["b.go","a.go"],"content":"hello","file_path":"a.go"},"tool_name":"Write"}`))
	if err != nil {
		t.Fatal(err)
	}
	if a.Action != b.Action || a.Action != `Write {"content":"hello","file_path":"a.go","files":["b.go","a.go"]}` {
		t.Fatalf("unstable canonical action %q", a.Action)
	}
	if strings.Join(a.Files, ",") != "a.go,b.go" {
		t.Fatal(a.Files)
	}
	patch, err := Decode("codex", "pre", []byte(`{"tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if patch.Action == "*** Begin Patch" {
		t.Fatal("patch interpreted as shell command")
	}
}

func TestNoInventedStatusOrIdentity(t *testing.T) {
	for _, p := range []string{`{"tool_name":"Bash","tool_response":{"stdout":"Exit code 0"}}`, `{"tool_name":"Bash","tool_response":{"stdout":"error: failed, exit 2"}}`, `{"tool_name":"Bash","tool_response":{"exit_code":"1"}}`} {
		e, err := Decode("claude", "post", []byte(p))
		if err != nil {
			t.Fatal(err)
		}
		if e.ExitCode != nil || e.Failed || e.SessionID != "" || e.RunID != "" {
			t.Fatalf("invented evidence: %#v", e)
		}
	}
	e, err := Decode("claude", "substart", []byte(`{"session_id":"s"}`))
	if err != nil {
		t.Fatal(err)
	}
	if e.RunID != "" || e.ParentID != "" {
		t.Fatal("invented subagent identity")
	}
	e, err = Decode("pi", "pre", []byte(`{"toolName":"bash","input":{"command":"false"},"isError":true,"exitCode":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if e.ExitCode != nil || e.Failed {
		t.Fatal("pre hook established execution")
	}
}

func TestDecodeRejectsUnsupportedAndMalformed(t *testing.T) {
	for _, v := range []struct{ host, phase, input string }{
		{"claude", "post", `{"exit_code":1,"tool_response":{"exit_code":0}}`}, {"pi", "post", `{"exit_code":-1}`}, {"unknown", "pre", `{}`}, {"windsurf", "start", `{}`}, {"devin", "substart", `{}`}, {"claude", "pre", `null`}, {"claude", "pre", `{}` + `{}`}, {"claude", "pre", `{"session_id":"s","session_id":"x"}`}, {"claude", "pre", `{"tool_input":{"x":1,"x":2}}`}, {"claude", "post", `{"exit_code":1.5}`}, {"claude", "pre", string([]byte{'{', '"', 'x', '"', ':', '"', 255, '"', '}'})}, {"claude", "pre", strings.Repeat(" ", 1<<20) + `{}`},
	} {
		if _, err := Decode(v.host, v.phase, []byte(v.input)); err == nil {
			t.Fatalf("accepted %+v", v)
		}
	}
}

func TestRespondPreservesHostControls(t *testing.T) {
	for _, h := range hosts {
		t.Run(h.name, func(t *testing.T) {
			for _, response := range []hooks.Response{{Decision: hooks.Allow}, {Decision: hooks.SoftWarn, Reason: "check this"}, {Decision: hooks.Allow, Degraded: true}, {Decision: "garbage"}, {Decision: hooks.HardBlock, Degraded: true}} {
				var out bytes.Buffer
				if err := Respond(h.name, "pre", response, &out); err != nil {
					t.Fatal(err)
				}
				text := out.String()
				for _, forbidden := range []string{`"allow"`, `"approve"`, `"updatedInput"`, `"updated_input"`, `"continue":false`, `"block":true`, `"deny"`} {
					if strings.Contains(text, forbidden) {
						t.Fatalf("host control overridden: %s", text)
					}
				}
			}
			var out bytes.Buffer
			err := Respond(h.name, "pre", hooks.Response{Decision: hooks.HardBlock, Reason: "receipt matched"}, &out)
			if h.name == "windsurf" {
				if !errors.Is(err, ErrBlocked) || out.Len() != 0 {
					t.Fatal(err, out.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var response map[string]any
			if err := json.Unmarshal(out.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			switch h.name {
			case "claude", "codex":
				if object(response["hookSpecificOutput"])["permissionDecision"] != "deny" {
					t.Fatal(response)
				}
			case "grok", "gemini":
				if response["decision"] != "deny" {
					t.Fatal(response)
				}
			case "cursor":
				if response["permission"] != "deny" {
					t.Fatal(response)
				}
			case "devin":
				if response["decision"] != "block" {
					t.Fatal(response)
				}
			case "pi", "opencode":
				if response["block"] != true {
					t.Fatal(response)
				}
			}
			out.Reset()
			if err := Respond(h.name, "post", hooks.Response{Decision: hooks.HardBlock}, &out); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "deny") || strings.Contains(out.String(), "block") {
				t.Fatal("post hook attempted retroactive denial")
			}
		})
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }
func TestRespondWriterFailure(t *testing.T) {
	if err := Respond("claude", "pre", hooks.Response{Decision: hooks.HardBlock}, brokenWriter{}); err == nil {
		t.Fatal("lost write failure")
	}
}

func TestCanonicalScalarAndArrayArguments(t *testing.T) {
	for _, tc := range []struct{ input, action string }{{`{"tool_name":"mcp__test","tool_input":"one"}`, `mcp__test "one"`}, {`{"tool_name":"mcp__test","tool_input":["a","b"]}`, `mcp__test ["a","b"]`}, {`{"tool_name":"mcp__test","tool_input":null}`, `mcp__test null`}} {
		got, err := Decode("codex", "pre", []byte(tc.input))
		if err != nil {
			t.Fatal(err)
		}
		if got.Action != tc.action {
			t.Fatalf("got %q want %q", got.Action, tc.action)
		}
	}
}
