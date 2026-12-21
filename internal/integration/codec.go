package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/beastgotfried/witherdb/internal/hooks"
)

var ErrBlocked = errors.New("witherdb blocked the action")

type Event struct {
	SessionID, RunID, ParentID, ToolID, ToolName, Action, CWD, LeaseID string
	Files                                                              []string
	ExitCode                                                           *int
	Evidence                                                           string
	Failed                                                             bool
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
func firstObject(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		if v := object(m[k]); v != nil {
			return v
		}
	}
	return nil
}

// Decode never reads transcripts or interprets free text as execution status.
func Decode(name, phase string, input []byte) (Event, error) {
	h, err := host(name)
	if err != nil {
		return Event{}, err
	}
	if !validPhase(h, phase) {
		return Event{}, fmt.Errorf("%s has no supported %s hook", name, phase)
	}
	m, err := decodeObject(input)
	if err != nil {
		return Event{}, err
	}
	e := Event{SessionID: str(m, "session_id"), RunID: str(m, "run_id"), ParentID: str(m, "parent_id", "parent_session_id"), ToolID: str(m, "tool_use_id", "tool_call_id"), ToolName: str(m, "tool_name"), CWD: str(m, "cwd"), LeaseID: str(m, "lease_id")}
	argsValue := value(m, "tool_input", "input")
	args := object(argsValue)
	result := firstObject(m, "tool_response", "tool_result", "result")
	switch name {
	case "claude", "codex":
		if phase == "substart" || phase == "subend" {
			e.RunID = str(m, "agent_id")
		} else if id := str(m, "agent_id"); id != "" {
			e.RunID = id
		}
	case "grok":
		e.LeaseID = str(m, "lease_id", "leaseId")
		e.SessionID = str(m, "sessionId")
		e.RunID = str(m, "runId", "agentId", "subagentId")
		e.ParentID = str(m, "parentId", "parentSessionId")
		e.ToolID = str(m, "toolCallId", "toolUseId")
		e.ToolName = str(m, "toolName")
		argsValue = value(m, "toolInput")
		args = object(argsValue)
		result = firstObject(m, "toolResult", "toolResponse")
	case "cursor":
		if e.SessionID == "" {
			e.SessionID = str(m, "conversation_id")
		}
		if phase == "substart" || phase == "subend" {
			e.RunID = str(m, "subagent_id", "agent_id")
		} else if id := str(m, "subagent_id", "agent_id"); id != "" {
			e.RunID = id
		}
	case "windsurf":
		e.SessionID = str(m, "trajectory_id")
		argsValue = value(m, "tool_info")
		args = object(argsValue)
		result = args
		e.ToolName = str(args, "mcp_tool_name")
		if e.ToolName == "" {
			e.ToolName = str(m, "agent_action_name")
		}
		e.CWD = str(args, "cwd")
	case "pi":
		e.LeaseID = str(m, "lease_id", "leaseId")
		e.ToolID = str(m, "toolCallId")
		e.ToolName = str(m, "toolName")
		argsValue = value(m, "input")
		args = object(argsValue)
		result = firstObject(m, "structuredContent", "details")
	case "opencode":
		e.LeaseID = str(m, "leaseID")
		e.SessionID = str(m, "sessionID")
		e.RunID = str(m, "runID")
		e.ParentID = str(m, "parentID")
		e.ToolID = str(m, "callID")
		e.ToolName = str(m, "tool")
		argsValue = value(m, "args")
		args = object(argsValue)
		result = object(m["metadata"])
	}
	if e.RunID == "" && phase != "substart" && phase != "subend" {
		e.RunID = e.SessionID
	}
	if e.CWD == "" {
		e.CWD = str(args, "cwd", "working_directory", "workdir")
	}
	if shellTool(e.ToolName) {
		e.Action = str(args, "command", "command_line", "cmd")
	}
	if e.Action == "" && e.ToolName != "" {
		raw, err := json.Marshal(argsValue)
		if err != nil {
			return Event{}, err
		}
		e.Action = e.ToolName + " " + string(raw)
	}
	paths := map[string]bool{}
	for _, source := range []map[string]any{args, m} {
		for _, key := range []string{"file_path", "path", "filePath"} {
			if p := str(source, key); p != "" {
				paths[p] = true
			}
		}
		for _, key := range []string{"files", "paths"} {
			if a, ok := source[key].([]any); ok {
				for _, v := range a {
					if p, ok := v.(string); ok && p != "" {
						paths[p] = true
					}
				}
			}
		}
	}
	for p := range paths {
		e.Files = append(e.Files, p)
	}
	sort.Strings(e.Files)
	// Only typed status fields in post-execution events establish an outcome.
	if phase == "post" || phase == "failure" {
		for _, src := range []map[string]any{result, m} {
			keys := []string{"exit_code", "exitCode"}
			if name == "opencode" {
				keys = append(keys, "exit")
			}
			for _, key := range keys {
				if n, ok := src[key].(json.Number); ok {
					i, err := n.Int64()
					if err != nil || int64(int(i)) != i {
						return Event{}, fmt.Errorf("invalid %s", key)
					}
					v := int(i)
					if v < 0 || v > 255 || e.ExitCode != nil && *e.ExitCode != v {
						return Event{}, fmt.Errorf("invalid or conflicting exit status")
					}
					e.ExitCode = &v
				}
			}
			for _, key := range []string{"isError", "is_error", "failed"} {
				if b, ok := src[key].(bool); ok && b {
					e.Failed = true
				}
			}
		}
		if e.ExitCode != nil && *e.ExitCode != 0 {
			e.Failed = true
		}
		if phase == "failure" {
			e.Failed = true
		}
		if v := str(m, "error"); v != "" {
			e.Evidence = v
			e.Failed = true
		}
		if v := str(result, "error"); v != "" {
			e.Evidence = v
			e.Failed = true
		}
		if e.ExitCode != nil && e.Evidence == "" {
			e.Evidence = fmt.Sprintf("host reported exit code %d", *e.ExitCode)
		}
		if e.Failed && e.Evidence == "" {
			e.Evidence = "host reported tool failure"
		}
	}
	return e, nil
}

// Respond emits only a native hook response. An allow never grants host permissions.
func Respond(name, phase string, decision hooks.Response, out io.Writer) error {
	h, err := host(name)
	if err != nil {
		return err
	}
	if !validPhase(h, phase) {
		return fmt.Errorf("%s has no supported %s hook", name, phase)
	}
	deny := phase == "pre" && !decision.Degraded && decision.Decision == hooks.HardBlock
	reason := decision.Reason
	if reason == "" && deny {
		reason = "Action blocked by witherDB"
	}
	warning := decision.Decision == hooks.SoftWarn || decision.Degraded
	response := map[string]any{}
	if decision.LeaseID != "" {
		response["lease_id"] = decision.LeaseID
	}
	switch name {
	case "claude", "codex":
		if deny {
			response["hookSpecificOutput"] = map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}
		} else if warning && reason != "" {
			response["systemMessage"] = reason
		}
	case "grok":
		if deny {
			response["decision"] = "deny"
			response["reason"] = reason
		}
	case "devin":
		if deny {
			response["decision"] = "block"
			response["reason"] = reason
		}
	case "gemini":
		if deny {
			response["decision"] = "deny"
			response["reason"] = reason
		} else if warning && reason != "" {
			response["systemMessage"] = reason
		}
	case "cursor":
		if deny {
			response["permission"] = "deny"
			response["user_message"] = reason
			response["agent_message"] = reason
		}
	case "windsurf":
		if deny {
			return ErrBlocked
		}
		return nil
	case "pi", "opencode":
		if deny {
			response["block"] = true
			response["reason"] = reason
		} else if warning && reason != "" {
			response["warning"] = reason
		}
	}
	// Empty stdout is the documented no-op for Cursor command hooks. An explicit
	// allow response can override native controls and is deliberately never emitted.
	if name == "cursor" && !deny {
		return nil
	}
	return json.NewEncoder(out).Encode(response)
}

func decodeObject(input []byte) (map[string]any, error) {
	if len(input) > 1<<20 {
		return nil, fmt.Errorf("hook/config JSON exceeds 1 MiB")
	}
	if !utf8.Valid(input) {
		return nil, fmt.Errorf("invalid UTF-8 JSON")
	}
	d := json.NewDecoder(bytes.NewReader(input))
	d.UseNumber()
	v, err := readJSON(d)
	if err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing JSON data")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected JSON object")
	}
	return m, nil
}
func readJSON(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return t, nil
	}
	switch delim {
	case '{':
		m := map[string]any{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			s, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("invalid object key")
			}
			if _, ok := m[s]; ok {
				return nil, fmt.Errorf("duplicate key %q", s)
			}
			v, err := readJSON(d)
			if err != nil {
				return nil, err
			}
			m[s] = v
		}
		_, err = d.Token()
		return m, err
	case '[':
		a := []any{}
		for d.More() {
			v, err := readJSON(d)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err = d.Token()
		return a, err
	}
	return nil, fmt.Errorf("unexpected delimiter %s", strings.TrimSpace(string(delim)))
}

func shellTool(name string) bool {
	switch name {
	case "Bash", "bash", "Shell", "shell", "exec", "exec_command", "run_shell_command", "run_terminal_cmd", "pre_run_command", "post_run_command":
		return true
	}
	return false
}

func value(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return map[string]any{}
}
