package integration

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/beastgotfried/witherdb/internal/hooks"
)

func TestPiTypedOutcomeAndFailureClass(t *testing.T) {
	for _, tc := range []struct {
		name, command, status, indicators, class string
		failed, invalid                          bool
	}{
		{"pytest fixture", "pytest -q -p no:cacheprovider test_total.py", `"isError":true,"structuredContent":{"exit_code":1}`, `["pytest_assertion","pytest_failed"]`, "assertion", true, false},
		{"module pytest", "python3 -m pytest -q", `"isError":true`, `["pytest_assertion","pytest_failed"]`, "assertion", true, false},
		{"compile", "go test ./...", `"structuredContent":{"exit_code":1}`, `["go_compile","go_build_failed"]`, "compile", true, false},
		{"build", "go build ./...", `"isError":true`, `["go_compile"]`, "compile", true, false},
		{"tsc", "tsc --noEmit", `"details":{"exitCode":2},"isError":true`, `["ts_compile"]`, "compile", true, false},
		{"eslint", "eslint .", `"isError":true`, `["eslint_diagnostic","eslint_failed"]`, "lint", true, false},
		{"success", "pytest", `"isError":false,"structuredContent":{"exit_code":0}`, `["pytest_assertion","pytest_failed"]`, "", false, false},
		{"text alone", "pytest", `"error":"private text", "content":[{"text":"E assert 41 == 42\n1 failed in 0.1s"}]`, `["pytest_assertion","pytest_failed"]`, "", false, false},
		{"no indicators", "pytest", `"isError":true`, `[]`, "", true, false},
		{"arbitrary class", "pytest", `"isError":true,"failure_class":"assertion"`, `[]`, "", true, false},
		{"unknown indicator", "pytest", `"isError":true`, `["pytest_assertion","pytest_failed","invented"]`, "", true, false},
		{"environment", "pytest", `"isError":true`, `["pytest_assertion","pytest_failed","uncertain"]`, "", true, false},
		{"bounded output", "pytest", `"isError":true`, `["incomplete"]`, "", true, false},
		{"wrong tool", "cat", `"isError":true`, `["pytest_assertion","pytest_failed"]`, "", true, false},
		{"incomplete diagnostic", "pytest", `"isError":true`, `["pytest_assertion"]`, "", true, false},
		{"mixed diagnostic", "pytest", `"isError":true`, `["pytest_assertion","pytest_failed","go_compile"]`, "", true, false},
		{"mixed compiler diagnostic", "go build", `"isError":true`, `["go_compile","pytest_assertion"]`, "", true, false},
		{"Pi timeout", "cd . && go test ./...", `"isError":true`, `["host_timeout"]`, "timeout", true, false},
		{"not a timeout", "npm test", `"isError":true,"structuredContent":{"exit_code":124}`, `["host_timeout"]`, "", true, false},
		{"Vitest discovery", "npm test", `"isError":true,"structuredContent":{"exit_code":1}`, `["empty_suite"]`, "empty_suite", true, false},
		{"timeout mixed with compile", "tsc --noEmit", `"isError":true,"structuredContent":{"exit_code":1}`, `["host_timeout","ts_compile"]`, "", true, false},
		{"timeout code", "pytest", `"isError":true,"structuredContent":{"exit_code":124}`, `["pytest_assertion","pytest_failed"]`, "", true, false},
		{"lint configuration code", "eslint .", `"isError":true,"structuredContent":{"exit_code":2}`, `["eslint_diagnostic","eslint_failed"]`, "", true, false},
		{"compound", "pytest; false", `"isError":true`, `["pytest_assertion","pytest_failed"]`, "", true, false},
		{"contradiction success", "pytest", `"isError":false,"structuredContent":{"exit_code":1}`, `["pytest_assertion","pytest_failed"]`, "", false, true},
		{"contradiction failure", "pytest", `"isError":true,"structuredContent":{"exit_code":0}`, `["pytest_assertion","pytest_failed"]`, "", false, true},
		{"contradiction codes", "pytest", `"details":{"exitCode":2},"structuredContent":{"exit_code":1}`, `[]`, "", false, true},
		{"contradiction booleans", "pytest", `"isError":true,"details":{"isError":false}`, `[]`, "", false, true},
		{"invalid code", "pytest", `"isError":true,"structuredContent":{"exit_code":"1"}`, `[]`, "", false, true},
		{"invalid boolean", "pytest", `"isError":"true"`, `[]`, "", false, true},
		{"invalid number", "pytest", `"structuredContent":{"exit_code":1.2}`, `[]`, "", false, true},
		{"invalid range", "pytest", `"structuredContent":{"exit_code":256}`, `[]`, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{"toolName":"bash","input":{"command":` + strconvJSON(tc.command) + `},` + tc.status + `,"failure_indicators":` + tc.indicators + `}`
			for _, phase := range []string{"post", "failure"} {
				e, err := Decode("pi", phase, []byte(payload))
				if tc.invalid {
					if err == nil {
						t.Fatalf("accepted contradictory/invalid evidence: %#v", e)
					}
					continue
				}
				if err != nil || e.Failed != tc.failed || e.FailureClass != tc.class || strings.Contains(e.Evidence, "private") {
					t.Fatalf("phase %s: %#v, %v", phase, e, err)
				}
			}
		})
	}
}

func strconvJSON(v string) string { b, _ := json.Marshal(v); return string(b) }

func TestPiTypedSuccessDoesNotInventExitCode(t *testing.T) {
	for _, tc := range []struct {
		host, phase, payload string
		succeeded            bool
	}{
		{"pi", "post", `{"toolName":"read","isError":false}`, true},
		{"pi", "post", `{"toolName":"write","isError":false,"details":{"failed":false}}`, true},
		{"pi", "post", `{"toolName":"read","content":[{"text":"success"}]}`, false},
		{"pi", "post", `{"toolName":"read","failed":false}`, false},
		{"pi", "post", `{"toolName":"read","isError":true}`, false},
		{"pi", "pre", `{"toolName":"read","isError":false}`, false},
		{"claude", "post", `{"tool_name":"Read","isError":false}`, false},
	} {
		e, err := Decode(tc.host, tc.phase, []byte(tc.payload))
		if err != nil || e.Succeeded != tc.succeeded || e.ExitCode != nil {
			t.Fatalf("%s %s: %#v, %v", tc.host, tc.phase, e, err)
		}
	}
	if _, err := Decode("pi", "post", []byte(`{"isError":false,"structuredContent":{"exit_code":1}}`)); err == nil {
		t.Fatal("conflicting typed success accepted")
	}
}

func TestPiPostFeedbackAndLeaseResponse(t *testing.T) {
	for _, phase := range []string{"pre", "post", "failure", "start", "end"} {
		for _, degraded := range []bool{false, true} {
			var out bytes.Buffer
			if err := Respond("pi", phase, hooks.Response{Decision: hooks.SoftWarn, Reason: "change the failed input before retrying", LeaseID: "transport-only-lease", Degraded: degraded}, &out); err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			wantFeedback := !degraded && (phase == "post" || phase == "failure")
			if (got["feedback"] != nil) != wantFeedback || got["lease_id"] != "transport-only-lease" || got["warning"] == nil || got["block"] != nil {
				t.Fatalf("phase %s degraded %v: %s", phase, degraded, out.String())
			}
		}
	}
}

// runPiPlugin uses only disposable stubs and the generated Node-only extension.
func runPiPlugin(t *testing.T, harness string) []map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "hook-stub")
	stub := `#!/usr/bin/env node
import fs from "node:fs";
const phase = process.argv[4];
let input = "";
for await (const chunk of process.stdin) input += chunk;
const payload = JSON.parse(input);
fs.appendFileSync(process.env.PI_CALLS, JSON.stringify({ phase, payload }) + "\n");
const mode = process.env.PI_MODE || "default";
const lease = { lease_id: "lease-" + mode };
let response = phase === "start" || phase === "pre" || phase === "post" || phase === "failure" ? lease : {};
if (mode === "missing") response = {};
if (mode === "warn" && phase === "pre") response = { ...lease, warning: "Inspect the changed dependency before retrying." };
if (mode === "warn" && ["post", "failure"].includes(phase)) response = { ...lease, feedback: "Confirmed assertion failure; fix the input before retrying." };
if (mode === "same" && ["pre", "post", "failure"].includes(phase)) response = { ...lease, warning: "Same warning", feedback: phase !== "pre" ? "Same warning" : undefined };
if (mode === "block" && phase === "pre") response = { ...lease, block: true, reason: "Unchanged dependency matches receipt 17. Change the input or use an override." };
if (mode === "parallel" && phase === "pre") response = { ...lease, warning: "Warning for " + payload.toolCallId };
if (mode === "slow") await new Promise((resolve) => setTimeout(resolve, 150));
if (mode === "badlease") response = { lease_id: "invalid\nlease" };
process.stdout.write(JSON.stringify(response));
`
	// Use a .mjs stub behind an executable shell launcher for portable Node ESM.
	stubPath := exe + ".mjs"
	if err := os.WriteFile(stubPath, []byte(strings.TrimPrefix(stub, "#!/usr/bin/env node\n")), 0600); err != nil {
		t.Fatal(err)
	}
	launcher := "#!/bin/sh\nexec " + shellQuote(node) + " " + shellQuote(stubPath) + " \"$@\"\n"
	if err := os.WriteFile(exe, []byte(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	h, _ := host("pi")
	plugin := filepath.Join(dir, "plugin.mjs")
	if err := os.WriteFile(plugin, []byte(desired(h, exe, "", true).Content), 0600); err != nil {
		t.Fatal(err)
	}
	common := `
import assert from "node:assert/strict";
import fs from "node:fs";
import { pathToFileURL } from "node:url";
const plugin = await import(pathToFileURL(process.argv[1]));
const events = {};
plugin.default({ on: (name, handler) => { events[name] = handler; } });
const notifications = [];
const context = (id, hasUI = false) => ({ cwd: "/disposable", sessionManager: { getSessionId: () => id }, hasUI, ui: { notify: (text) => notifications.push(text) } });
const ctx = context("one");
const call = (id = "call") => ({ toolName: "bash", toolCallId: id, input: { command: "pytest -q test_total.py" } });
const result = (id = "call", text = "E       assert 41 == 42\n1 failed in 0.01s") => ({ ...call(id), isError: true, content: [{ type: "text", text }], details: { untouched: true }, structuredContent: { exit_code: 1, output: "PRIVATE_OUTPUT", extra: "keep" }, usage: { untouched: true } });
const calls = () => fs.readFileSync(process.env.PI_CALLS, "utf8").trim().split("\n").map(JSON.parse);
`
	calls := filepath.Join(dir, "calls.jsonl")
	cmd := exec.Command(node, "--input-type=module", "-e", common+harness, plugin)
	cmd.Env = append(os.Environ(), "PI_CALLS="+calls)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated Pi plugin: %v\n%s", err, output)
	}
	var got []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(read(t, calls)), []byte("\n")) {
		var v map[string]any
		if err := json.Unmarshal(line, &v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	return got
}

func TestPiFeedbackVisibleAndPreservesResults(t *testing.T) {
	calls := runPiPlugin(t, `
await events.session_start({ transcript: "PRIVATE_TRANSCRIPT" }, ctx);
process.env.PI_MODE = "warn";
assert.equal(await events.tool_call(call(), ctx), undefined);
const original = result();
const patch = await events.tool_result(original, ctx);
assert.equal(original.content.length, 1);
assert.equal(patch.content[0], original.content[0]);
assert.equal(patch.structuredContent, original.structuredContent);
assert.equal(patch.isError, undefined);
assert.equal(patch.details, undefined);
assert.equal(patch.usage, undefined);
assert.equal(patch.content.length, 3);
assert.match(patch.content[1].text, /changed dependency/);
assert.match(patch.content[2].text, /Confirmed assertion failure/);
assert.equal(JSON.stringify(patch).includes("lease-"), false);
assert.equal(notifications.length, 0);
assert.equal(await events.tool_result(original, ctx), undefined);
const uiCtx = context("one", true);
process.env.PI_MODE = "same";
await events.tool_call(call("ui"), uiCtx);
const uiPatch = await events.tool_result(result("ui"), uiCtx);
assert.equal(uiPatch.content.length, 2);
assert.deepEqual(notifications, ["Same warning"]);
process.env.PI_MODE = "block";
assert.deepEqual(await events.tool_call(call("blocked"), uiCtx), { block: true, reason: "Unchanged dependency matches receipt 17. Change the input or use an override." });
await events.session_shutdown({}, ctx);
`)
	for _, call := range calls {
		raw, _ := json.Marshal(call)
		if bytes.Contains(raw, []byte("PRIVATE_")) {
			t.Fatalf("forwarded private output/transcript: %s", raw)
		}
		if call["phase"] == "failure" {
			e, err := Decode("pi", "failure", mustJSON(t, call["payload"]))
			if err != nil || e.FailureClass != "assertion" || !e.Failed {
				t.Fatalf("fixture failure lost: %#v, %v", e, err)
			}
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPiLeaseRecoveryAndReplacement(t *testing.T) {
	runPiPlugin(t, `
process.env.PI_MODE = "missing";
await events.session_start({}, ctx);
await events.session_shutdown({}, ctx);
assert.equal(calls().filter((v) => v.phase === "end").length, 0);
await events.session_start({}, ctx);
process.env.PI_MODE = "restart";
await events.tool_call(call(), ctx);
process.env.PI_MODE = "badlease";
await events.tool_result(result(), ctx);
await events.session_shutdown({}, ctx);
assert.equal(calls().filter((v) => v.phase === "end").at(-1).payload.lease_id, "lease-restart");
// A shutdown in flight captures its own token before the replacement starts.
process.env.PI_MODE = "old";
await events.session_start({}, ctx);
process.env.PI_MODE = "slow";
const closing = events.session_shutdown({}, ctx);
process.env.PI_MODE = "replacement";
await events.session_start({}, ctx);
await closing;
await events.session_shutdown({}, ctx);
const ends = calls().filter((v) => v.phase === "end");
assert.deepEqual(ends.slice(-2).map((v) => v.payload.lease_id), ["lease-old", "lease-replacement"]);
process.env.PI_MODE = "switch";
const other = context("two");
await events.session_start({}, other);
await events.session_shutdown({}, ctx); // A stale event from another session is ignored.
await events.tool_result(result("stale"), ctx);
await events.session_shutdown({}, other);
await events.session_shutdown({}, other); // Idempotent.
assert.equal(calls().filter((v) => v.phase === "end").at(-1).payload.session_id, "two");
assert.equal(calls().filter((v) => v.phase === "end").length, ends.length + 1);
assert.equal(calls().some((v) => v.payload.toolCallId === "stale"), false);
// Shutdown waits for a successful response already in flight before sending end.
process.env.PI_MODE = "slow";
const starting = events.session_start({}, ctx);
const pendingEnd = events.session_shutdown({}, ctx);
await Promise.all([starting, pendingEnd]);
assert.equal(calls().filter((v) => v.phase === "end").at(-1).payload.lease_id, "lease-slow");
// An older response cannot overwrite the token from a newer tool request.
process.env.PI_MODE = "initial";
await events.session_start({}, ctx);
process.env.PI_MODE = "slow";
const older = events.tool_call(call("older"), ctx);
process.env.PI_MODE = "newer";
await events.tool_call(call("newer"), ctx);
await older;
await events.session_shutdown({}, ctx);
assert.equal(calls().filter((v) => v.phase === "end").at(-1).payload.lease_id, "lease-newer");
`)
}

func TestPiParallelWarningsFollowTheirOwnToolResult(t *testing.T) {
	runPiPlugin(t, `
await events.session_start({}, ctx);
process.env.PI_MODE = "parallel";
await Promise.all([events.tool_call(call("first"), ctx), events.tool_call(call("second"), ctx)]);
const [second, first] = await Promise.all([events.tool_result(result("second"), ctx), events.tool_result(result("first"), ctx)]);
assert.match(first.content.at(-1).text, /Warning for first$/);
assert.match(second.content.at(-1).text, /Warning for second$/);
await events.session_shutdown({}, ctx);
`)
}

func TestPiFailureIndicatorsStayConservativeAndBounded(t *testing.T) {
	calls := runPiPlugin(t, `
await events.session_start({}, ctx);
const base = "E       assert 41 == 42\n1 failed in 0.01s";
for (const [id, text] of [["fixture", base], ["network", base + "\nConnection refused"], ["flaky", base + "\nflaky rerun"], ["timeout", base + "\ncommand timed out"], ["environment", base + "\nModuleNotFoundError: private"], ["mixed", "E       assert 41 == 42\n== 1 failed, 1 error in 0.01s =="], ["oversized", base + "x".repeat(20000)], ["compile", "main.go:3:2: undefined: missing"], ["lint", "  2:3  error  Unexpected console statement  no-console\n✖ 1 problem (1 error, 0 warnings)"]]) {
  const event = result(id, text);
  if (id === "compile") event.input.command = "go build ./...";
  if (id === "lint") event.input.command = "eslint .";
  await events.tool_result(event, ctx);
}
const textOnly = result("text-only", base); delete textOnly.isError; delete textOnly.structuredContent;
await events.tool_result(textOnly, ctx);
await events.session_shutdown({}, ctx);
`)
	want := map[string]string{"fixture": "assertion", "compile": "compile", "lint": "lint"}
	for _, call := range calls {
		if call["phase"] != "post" && call["phase"] != "failure" {
			continue
		}
		e, err := Decode("pi", call["phase"].(string), mustJSON(t, call["payload"]))
		if err != nil || e.FailureClass != want[e.ToolID] {
			t.Fatalf("unexpected classification: %#v, %v", e, err)
		}
		raw := mustJSON(t, call["payload"])
		if len(raw) > 1024 || bytes.Contains(raw, []byte("assert 41")) || bytes.Contains(raw, []byte("private")) {
			t.Fatalf("output leaked or unbounded: %s", raw)
		}
	}
}

func TestPiCompilerDiagnostics(t *testing.T) {
	calls := runPiPlugin(t, `
await events.session_start({},ctx);
const build = JSON.stringify({Action:"build-output",ImportPath:"local",Output:"./main.go:2:5: undefined: privateName\n"});
const fail = JSON.stringify({Action:"build-fail",ImportPath:"local"});
const frame = JSON.stringify({Action:"fail",Package:"local",FailedBuild:"local"});
const go = "go test -json ./...";
for (const [id, command, output, status] of [
 ["python","python3 -I -S -B -m py_compile sample.py",'  File "sample.py", line 1\n    def privateName(:\nSyntaxError: invalid syntax',1],
 ["python-mismatch","python3 -m py_compile sample.py",'  File "other.py", line 1\nSyntaxError: invalid syntax',1],
 ["python-bare","python3 -m py_compile sample.py","SyntaxError: invalid syntax",1],
 ["ts","tsc --noEmit","sample.tsx(3,2): error TS2322: Type 'privateName' is not assignable.",2],
 ["ts-pretty","./node_modules/.bin/tsc --noEmit","sample.ts:3:2 - error TS2304: Cannot find name 'privateName'.",2],
 ["ts-missing","tsc --noEmit","sample.ts(3,2): error TS2307: Cannot find module 'privateName'.",2],
 ["go-json",go,[build,fail,frame,"","Command exited with code 1"].join("\n"),1],
 ["go-mixed",go,[build,fail,frame,JSON.stringify({Action:"run",Test:"TestExample"})].join("\n"),1],
 ["go-runtime",go,JSON.stringify({Action:"output",Package:"local",Output:build+"\n"+fail}),1],
 ["go-incomplete",go,build,1],
 ["go-timeout",go,build+"\n"+fail+"\n"+frame,124],
 ["go-plain","go build ./...","# local\n./main.go:2:18: undefined: privateName",1],
 ["go-linker","go build ./...","link: undefined: privateName",1],
 ["gofmt","gofmt -l server.go","server.go:5:13: expected ')', found '{'",2],
 ["gofmt-style","gofmt -l server.go","server.go",2],
 ["gofmt-mismatch","gofmt -l server.go","other.go:5:13: expected ')', found '{'",2],
 ["go-identifier","go build ./...","./main.go:2:18: undefined: connection",1],
 ["ts-filename","tsc --noEmit","src/network.ts(1,7): error TS2322: Type 'number' is not assignable to type 'string'.",2],
 ["python-filename","python -m py_compile retry.py",'  File "retry.py", line 9\nSyntaxError: invalid syntax',1],
 ["go-transient","go build ./...","./main.go:2:3: undefined: name\ngo: connection refused",1],
 ["go-transient2","go build ./...","./main.go:2:3: undefined: name\ncommand timed out",1],
]) {
  const e=result(id,output);e.input.command=command;e.structuredContent.exit_code=status;
  await events.tool_result(e,ctx);
}
await events.session_shutdown({},ctx);
`)
	want := map[string]bool{"go-json": true, "go-plain": true, "python": true, "ts": true, "ts-pretty": true, "gofmt": true, "go-identifier": true, "python-filename": true, "ts-filename": true}
	got := 0
	for _, call := range calls {
		if call["phase"] != "failure" {
			continue
		}
		payload := mustJSON(t, call["payload"])
		e, err := Decode("pi", "failure", payload)
		if err != nil || !e.Failed || bytes.Contains(payload, []byte("privateName")) || (e.FailureClass == "compile") != want[e.ToolID] {
			t.Errorf("classification %s: %q, %v", e.ToolID, e.FailureClass, err)
		}
		if want[e.ToolID] {
			got++
		}
	}
	if got != len(want) {
		t.Fatalf("missing diagnostics: %d", got)
	}
}

// Opt in with an existing Pi 1.10.0 package and pytest executable. This runs the
// real SDK and Bash tool against a synthetic offline stream, with isolated
// settings, credentials and resources. No provider, daemon or benchmark runs.
func TestPiSDKOfflinePytestFeedbackAndBlock(t *testing.T) {
	sdk := os.Getenv("WITHERDB_PI_SDK")
	pytest := os.Getenv("WITHERDB_PI_PYTEST")
	if sdk == "" || pytest == "" {
		t.Skip("set WITHERDB_PI_SDK and WITHERDB_PI_PYTEST for the optional real Pi 1.10.0 contract test")
	}
	if !filepath.IsAbs(sdk) || !filepath.IsAbs(pytest) || strings.ContainsAny(pytest, " \t\n\r'\"$`;&|") {
		t.Fatal("SDK and pytest must be absolute paths; pytest path must contain no shell metacharacters")
	}
	calls := runPiPlugin(t, `
const path = await import("node:path");
const root = process.env.WITHERDB_PI_SDK;
assert.equal(JSON.parse(fs.readFileSync(path.join(root, "package.json"), "utf8")).version, "1.10.0");
// Any unexpected network request fails this test before reaching a provider.
globalThis.fetch = () => { throw new Error("offline SDK test forbids network"); };
const sdk = await import(pathToFileURL(path.join(root, "dist/index.js")));
const ai = await import(pathToFileURL(path.join(root, "node_modules/@earendil-works/pi-ai/dist/index.js")));
const base = path.dirname(process.argv[1]);
const cwd = path.join(base, "fixture");
const agentDir = path.join(base, "agent");
fs.mkdirSync(cwd); fs.mkdirSync(agentDir);
fs.writeFileSync(path.join(cwd, "dependency.txt"), "41\n");
fs.writeFileSync(path.join(cwd, "test_total.py"), 'from pathlib import Path\ndef test_total():\n    with Path("executions").open("a") as f: f.write("ran\\n")\n    assert int(Path("dependency.txt").read_text()) == 42\n');
const settingsManager = sdk.SettingsManager.inMemory({ compaction: { enabled: false }, retry: { enabled: false } });
const modelRuntime = await sdk.ModelRuntime.create({ credentials: new ai.InMemoryCredentialStore(), modelsPath: null, modelsStorePath: path.join(base, "models-store"), allowModelNetwork: false, refreshOnCreate: false });
const model = modelRuntime.getModels().find((m) => !m.reasoning);
assert.ok(model);
// Bypass provider auth only for this offline synthetic stream.
modelRuntime.hasConfiguredAuth = () => true;
const errors = [];
const observed = [];
const resourceLoader = new sdk.DefaultResourceLoader({ cwd, agentDir, settingsManager, noExtensions: true, noSkills: true, noPromptTemplates: true, noThemes: true, noContextFiles: true, systemPrompt: "Offline contract test.", extensionFactories: [plugin.default, (pi) => {
  pi.on("tool_result", (event) => { observed.push(event); });
}] });
await resourceLoader.reload();
const { session } = await sdk.createAgentSession({ cwd, agentDir, modelRuntime, model, thinkingLevel: "off", settingsManager, sessionManager: sdk.SessionManager.inMemory(cwd), resourceLoader, tools: ["bash"] });
const runtime = new sdk.AgentSessionRuntime(session, { cwd, agentDir, modelRuntime, settingsManager, resourceLoader, diagnostics: [] }, async () => { throw new Error("no replacement requested"); });
let step = 0;
const contexts = [];
const command = process.env.WITHERDB_PI_PYTEST + " -q -p no:cacheprovider test_total.py";
session.agent.streamFunction = (selected, context) => {
  contexts.push(JSON.parse(JSON.stringify(context)));
  const tool = step++ % 2 === 0;
  const message = { role: "assistant", content: tool ? [{ type: "toolCall", id: "actual-" + step, name: "bash", arguments: { command } }] : [{ type: "text", text: "Checked." }], api: selected.api, provider: selected.provider, model: selected.id, stopReason: tool ? "toolUse" : "stop", timestamp: Date.now(), usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } } };
  const stream = ai.createAssistantMessageEventStream();
  queueMicrotask(() => { stream.push({ type: "done", reason: message.stopReason, message }); stream.end(); });
  return stream;
};
try {
  await session.bindExtensions({ onError: (error) => errors.push(error) });
  process.env.PI_MODE = "warn";
  await session.prompt("Run the fixture once.");
  assert.equal(observed.length, 1);
  assert.equal(observed[0].isError, true);
  assert.equal(observed[0].structuredContent.exit_code, 1);
  assert.match(observed[0].content[0].text, /assert 41 == 42/);
  assert.match(observed[0].structuredContent.output, /assert 41 == 42/);
  const visible = contexts.at(-1).messages.findLast((m) => m.role === "toolResult");
  assert.equal(visible.isError, true);
  assert.match(visible.content.map((c) => c.text || "").join("\n"), /changed dependency/);
  assert.match(visible.content.map((c) => c.text || "").join("\n"), /Confirmed assertion failure/);
  assert.equal(JSON.stringify(visible).includes("lease-"), false);
  assert.equal(fs.readFileSync(path.join(cwd, "executions"), "utf8"), "ran\n");
  // Rebind the real SDK's UI boundary and confirm both channels see feedback.
  const uiNotifications = [];
  session.extensionRunner.setUIContext({ notify: (text) => uiNotifications.push(text) });
  await session.prompt("Run the fixture with a UI.");
  assert.equal(observed.length, 2);
  assert.deepEqual(uiNotifications, ["Inspect the changed dependency before retrying.", "Confirmed assertion failure; fix the input before retrying."]);
  assert.equal(fs.readFileSync(path.join(cwd, "executions"), "utf8"), "ran\nran\n");
  process.env.PI_MODE = "block";
  await session.prompt("Retry the fixture.");
  assert.equal(observed.length, 2); // Blocked calls skip both execution and tool_result.
  assert.equal(fs.readFileSync(path.join(cwd, "executions"), "utf8"), "ran\nran\n");
  const blocked = contexts.at(-1).messages.findLast((m) => m.role === "toolResult");
  assert.equal(blocked.isError, true);
  assert.match(blocked.content.map((c) => c.text || "").join("\n"), /receipt 17/);
  process.env.PI_MODE = "reload";
  await session.reload();
  const reloadedEnds = calls().filter((v) => v.phase === "end");
  assert.equal(reloadedEnds.length, 1);
  assert.equal(reloadedEnds[0].payload.lease_id, "lease-block");
  // Raw AgentSession.dispose() skips shutdown. The host runtime awaits it.
  await runtime.dispose();
  assert.deepEqual(errors, []);
  const ends = calls().filter((v) => v.phase === "end");
  assert.equal(ends.length, 2);
  assert.equal(ends[0].payload.lease_id, "lease-block");
  assert.equal(ends[1].payload.lease_id, "lease-reload");
} finally { session.dispose(); }
`)
	var results int
	for _, call := range calls {
		if call["phase"] != "failure" {
			continue
		}
		results++
		e, err := Decode("pi", "failure", mustJSON(t, call["payload"]))
		if err != nil || e.FailureClass != "assertion" || e.ExitCode == nil || *e.ExitCode != 1 {
			t.Fatalf("real Pi pytest outcome: %#v, %v", e, err)
		}
	}
	if results != 2 {
		t.Fatalf("expected two actual failed pytest executions, got %d", results)
	}
}
