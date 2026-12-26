package integration

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneratedPluginsExerciseNativeContract(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable for generated plugin contract test")
	}
	for _, name := range []string{"pi", "opencode"} {
		t.Run(name, func(t *testing.T) {
			dir := temp(t)
			exe := filepath.Join(dir, "witherdb stub")
			script := `#!/bin/sh
printf '%s %s %s\n' "$1" "$2" "$3" >> "$TEST_PHASES"
cat >> "$TEST_PAYLOADS"
printf '\n' >> "$TEST_PAYLOADS"
if [ "$2" = pi ] && [ "$3" = start ]; then printf '{"lease_id":"contract-lease"}\n'; exit 0; fi
if [ "$3" != pre ]; then printf '{}\n'; exit 0; fi
case "$TEST_MODE" in
 block) printf '{"block":true,"reason":"matched receipt"}\n';;
 bad) printf 'broken JSON\n';;
 error) exit 2;;
 *) printf '{}\n';;
esac
`
			if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			h, _ := host(name)
			plugin := filepath.Join(dir, "plugin.mjs")
			if err := os.WriteFile(plugin, []byte(desired(h, exe, "", true).Content), 0600); err != nil {
				t.Fatal(err)
			}
			harness := `
import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";
const plugin = await import(pathToFileURL(process.argv[1]));
if (process.env.TEST_HOST === "pi") {
 const events = {};
 plugin.default({ on: (name, handler) => { events[name] = handler; } });
 const ctx = { cwd: "/repo", sessionManager: { getSessionId: () => "stable-session" }, hasUI: false };
 await events.session_start({ secretTranscript: "MUST_NOT_SEND" }, ctx);
 const event = { toolName: "bash", toolCallId: "tool-1", input: { command: "false" } };
 process.env.TEST_MODE = "block";
 assert.deepEqual(await events.tool_call(event, ctx), { block: true, reason: "matched receipt" });
 for (const mode of ["allow", "bad", "error"]) { process.env.TEST_MODE = mode; assert.equal(await events.tool_call(event, ctx), undefined); }
 await events.tool_result({ ...event, isError: true, content: [{ text: "MUST_NOT_SEND" }], structuredContent: { output: "MUST_NOT_SEND", exit_code: 5 } }, ctx);
 await events.session_shutdown({}, ctx);
} else {
 const handlers = await plugin.WitherDB({ directory: "/repo", client: { session: { get: async () => ({ data: { parentID: "parent-session" } }) } } });
 const input = { sessionID: "child-session", tool: "bash", callID: "tool-1", args: { command: "false" } };
 process.env.TEST_MODE = "block";
 await assert.rejects(handlers["tool.execute.before"](input, { args: input.args }), /matched receipt/);
 for (const mode of ["allow", "bad", "error"]) { process.env.TEST_MODE = mode; assert.equal(await handlers["tool.execute.before"](input, { args: input.args }), undefined); }
 await handlers["tool.execute.after"](input, { metadata: { exit: 5, output: "MUST_NOT_SEND" } });
 await handlers.event({ event: { type: "message.part.updated", properties: { part: { type: "tool", sessionID: "child-session", tool: "bash", callID: "tool-1", state: { status: "error", error: "typed tool failure", input: input.args } } } } });
 await handlers.event({ event: { type: "session.deleted", properties: { info: { id: "child-session", parentID: "parent-session" } } } });
}
`
			phases := filepath.Join(dir, "phases")
			payloads := filepath.Join(dir, "payloads")
			cmd := exec.Command(node, "--input-type=module", "-e", harness, plugin)
			cmd.Env = append(os.Environ(), "TEST_HOST="+name, "TEST_PHASES="+phases, "TEST_PAYLOADS="+payloads)
			if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
				t.Fatal(err, string(out))
			}
			data := string(read(t, payloads))
			if strings.Contains(data, "MUST_NOT_SEND") {
				t.Fatal("plugin forwarded full output or transcript")
			}
			lines := strings.Split(strings.TrimSpace(data), "\n")
			for _, line := range lines {
				var v map[string]any
				if err := json.Unmarshal([]byte(line), &v); err != nil {
					t.Fatal(err)
				}
			}
			calls := string(read(t, phases))
			for _, phase := range []string{"pre", "post", "failure"} {
				if name == "pi" && phase == "post" {
					continue
				}
				if !strings.Contains(calls, "hook "+name+" "+phase+"\n") {
					t.Fatal("missing "+phase, calls)
				}
			}
			if name == "pi" {
				if !strings.Contains(calls, "hook pi start\n") || !strings.Contains(calls, "hook pi end\n") {
					t.Fatal(calls)
				}
			} else {
				if !strings.Contains(calls, "hook opencode substart\n") || !strings.Contains(calls, "hook opencode subend\n") {
					t.Fatal(calls)
				}
			}
		})
	}
}
