package integration

import (
	"fmt"
	"path/filepath"
)

type hostSpec struct {
	name, directory, file, protocol, limitation string
	nested, grouped, versioned                  bool
	events                                      map[string]string
}

var hosts = []hostSpec{
	{name: "claude", directory: ".claude", file: "settings.json", protocol: "Claude Code command hooks", limitation: "Requires host support for configured lifecycle/tool events; host version and enforcement unverified", nested: true, grouped: true, events: map[string]string{"SessionStart": "start", "SessionEnd": "end", "PreToolUse": "pre", "PostToolUse": "post", "PostToolUseFailure": "failure", "SubagentStart": "substart", "SubagentStop": "subend"}},
	{name: "codex", directory: ".codex", file: "hooks.json", protocol: "Codex local command hooks", nested: true, grouped: true, limitation: "Requires /hooks review and trust; cloud orchestration does not load local command hooks; no dedicated failure event", events: map[string]string{"SessionStart": "start", "SessionEnd": "end", "PreToolUse": "pre", "PostToolUse": "post", "SubagentStart": "substart", "SubagentStop": "subend"}},
	{name: "cursor", directory: ".cursor", file: "hooks.json", protocol: "Cursor hooks version 1 (generic tool events)", limitation: "Older shell-only hook versions are unsupported; current documentation redirects to Grok Agents Window; live Cursor behavior unverified", nested: true, versioned: true, events: map[string]string{"sessionStart": "start", "sessionEnd": "end", "preToolUse": "pre", "postToolUse": "post", "postToolUseFailure": "failure", "subagentStart": "substart", "subagentStop": "subend"}},
	{name: "grok", directory: ".grok/hooks", file: "witherdb.json", protocol: "Grok Build Terminal UI PascalCase command hooks", nested: true, grouped: true, limitation: "Terminal UI only; requires /hooks-trust; Agents Window uses a different schema", events: map[string]string{"SessionStart": "start", "SessionEnd": "end", "PreToolUse": "pre", "PostToolUse": "post", "PostToolUseFailure": "failure", "SubagentStart": "substart", "SubagentStop": "subend"}},
	{name: "gemini", directory: ".gemini", file: "settings.json", protocol: "Gemini CLI command hooks", nested: true, grouped: true, limitation: "No dedicated failure or subagent lifecycle events", events: map[string]string{"SessionStart": "start", "SessionEnd": "end", "BeforeTool": "pre", "AfterTool": "post"}},
	{name: "devin", directory: ".devin", file: "hooks.v1.json", protocol: "Devin CLI hooks v1", grouped: true, limitation: "No documented subagent events; cloud SessionEnd unavailable", events: map[string]string{"SessionStart": "start", "SessionEnd": "end", "PreToolUse": "pre", "PostToolUse": "post"}},
	{name: "windsurf", directory: ".codeium/windsurf", file: "hooks.json", protocol: "Windsurf Cascade hooks", nested: true, limitation: "No session or subagent lifecycle hooks; post_run_command supplies no exit status; daemon start must be explicit", events: map[string]string{"pre_run_command": "pre", "post_run_command": "post", "pre_read_code": "pre", "post_read_code": "post", "pre_write_code": "pre", "post_write_code": "post", "pre_mcp_tool_use": "pre", "post_mcp_tool_use": "post"}},
	{name: "pi", directory: ".pi/agent", file: "extensions/witherdb.ts", protocol: "Pi 1.10.0 extension API", limitation: "Requires --host-version 1.10.0; no native subagent lifecycle event; extension trust remains host-controlled"},
	{name: "opencode", directory: ".config/opencode", file: "plugins/witherdb.js", protocol: "OpenCode 1.2.27 plugin API", limitation: "Requires --host-version 1.2.27; OpenCode v2 is unsupported; session.deleted is end, idle is not end"},
}

func host(name string) (hostSpec, error) {
	for _, h := range hosts {
		if h.name == name {
			return h, nil
		}
	}
	return hostSpec{}, fmt.Errorf("unsupported host %q (use integration list)", name)
}

func (h hostSpec) path(home string) string {
	return filepath.Join(home, filepath.FromSlash(h.directory))
}

func Supports(name, phase string) bool {
	h, err := host(name)
	return err == nil && validPhase(h, phase)
}

func validPhase(h hostSpec, phase string) bool {
	if h.name == "pi" {
		return phase == "start" || phase == "end" || phase == "pre" || phase == "post" || phase == "failure"
	}
	if h.name == "opencode" {
		return phase == "start" || phase == "end" || phase == "pre" || phase == "post" || phase == "failure" || phase == "substart" || phase == "subend"
	}
	for _, p := range h.events {
		if p == phase {
			return true
		}
	}
	return false
}
