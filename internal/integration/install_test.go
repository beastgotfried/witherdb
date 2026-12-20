package integration

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func call(t *testing.T, args []string, exe string) string {
	t.Helper()
	var out bytes.Buffer
	if err := Run(args, strings.NewReader(""), &out, exe); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func temp(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func argsFor(h hostSpec, action, dir string) []string {
	a := []string{action, h.name, "--dir", dir}
	if action == "install" {
		if h.name == "pi" {
			a = append(a, "--host-version", "1.10.0")
		}
		if h.name == "opencode" {
			a = append(a, "--host-version", "1.2.27")
		}
	}
	return a
}

func TestInstallRoundTripEveryHost(t *testing.T) {
	for _, h := range hosts {
		t.Run(h.name, func(t *testing.T) {
			dir := filepath.Join(temp(t), "config")
			exe := "/opt/a directory/a'$(touch never);witherdb"
			install := argsFor(h, "install", dir)
			call(t, append(install, "--dry-run"), exe)
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("dry-run wrote directory", err)
			}
			call(t, install, exe)
			p := filepath.Join(dir, filepath.FromSlash(h.file))
			before := read(t, p)
			if !strings.Contains(string(before), "hook") || strings.Contains(string(before), "__EXECUTABLE__") {
				t.Fatal("missing executable hook", string(before))
			}
			output := call(t, install, exe)
			if !strings.Contains(output, "already installed") {
				t.Fatal(output)
			}
			if !bytes.Equal(before, read(t, p)) {
				t.Fatal("repeat install changed config")
			}
			var status map[string]any
			if err := json.Unmarshal([]byte(call(t, argsFor(h, "status", dir), exe)), &status); err != nil {
				t.Fatal(err)
			}
			if status["state"] != "configured" || status["enforcement_verified"] != false {
				t.Fatal(status)
			}
			call(t, argsFor(h, "uninstall", dir), exe)
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatal("owned artifact remains", err)
			}
			if _, err := os.Stat(manifestPath(h, options{dir: dir})); !os.IsNotExist(err) {
				t.Fatal("manifest remains", err)
			}
			call(t, argsFor(h, "uninstall", dir), exe)
		})
	}
}

func TestPreserveConfigPermissionsAndLaterEdits(t *testing.T) {
	h, _ := host("claude")
	dir := temp(t)
	p := filepath.Join(dir, "settings.json")
	original := []byte(`{"permissions":{"deny":["Bash(rm *)"]},"trusted":false,"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"existing-check"}]}]},"large":9007199254740993}`)
	if err := os.WriteFile(p, original, 0640); err != nil {
		t.Fatal(err)
	}
	call(t, argsFor(h, "install", dir), "/bin/witherdb")
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0640 {
		t.Fatal(st, err)
	}
	backups, err := filepath.Glob(filepath.Join(dir, ".witherdb-backups", "settings.json.*"))
	if err != nil || len(backups) != 1 {
		t.Fatal(backups, err)
	}
	if !bytes.Equal(read(t, backups[0]), original) {
		t.Fatal("backup differs")
	}
	config, err := decodeObject(read(t, p))
	if err != nil {
		t.Fatal(err)
	}
	config["user_added"] = "preserve me"
	raw, _ := json.Marshal(config)
	if err := os.WriteFile(p, raw, 0640); err != nil {
		t.Fatal(err)
	}
	call(t, argsFor(h, "uninstall", dir), "/bin/witherdb")
	after, err := decodeObject(read(t, p))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := decodeObject(original)
	want["user_added"] = "preserve me"
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("config changed: %#v", after)
	}
}

func TestRefuseMalformedOrUnownedConfig(t *testing.T) {
	h, _ := host("claude")
	for _, input := range []string{`{"hooks":[]}`, `{"hooks":{"PreToolUse":{}}}`, `{"x":1,"x":2}`, `[]`, `{"hooks":null}`} {
		t.Run(input, func(t *testing.T) {
			dir := temp(t)
			p := filepath.Join(dir, h.file)
			if err := os.WriteFile(p, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			if err := Run(argsFor(h, "install", dir), nil, &bytes.Buffer{}, "/bin/witherdb"); err == nil {
				t.Fatal("accepted invalid config")
			}
			if string(read(t, p)) != input {
				t.Fatal("failed install modified config")
			}
		})
	}
	h, _ = host("cursor")
	dir := temp(t)
	p := filepath.Join(dir, h.file)
	os.WriteFile(p, []byte(`{"version":2}`), 0600)
	if err := Run(argsFor(h, "install", dir), nil, &bytes.Buffer{}, "/bin/witherdb"); err == nil {
		t.Fatal("accepted unsupported schema")
	}
	h, _ = host("pi")
	dir = temp(t)
	os.MkdirAll(filepath.Join(dir, "extensions"), 0700)
	p = filepath.Join(dir, h.file)
	os.WriteFile(p, []byte("user code"), 0600)
	if err := Run(argsFor(h, "install", dir), nil, &bytes.Buffer{}, "/bin/witherdb"); err == nil {
		t.Fatal("overwrote user plugin")
	}
	if string(read(t, p)) != "user code" {
		t.Fatal("modified plugin")
	}
}

func TestRefuseModifiedOwnedHooksAndSymlinks(t *testing.T) {
	h, _ := host("claude")
	dir := temp(t)
	call(t, argsFor(h, "install", dir), "/bin/witherdb")
	p := filepath.Join(dir, h.file)
	changed := bytes.ReplaceAll(read(t, p), []byte("/bin/witherdb"), []byte("/bin/edited"))
	os.WriteFile(p, changed, 0600)
	if err := Run(argsFor(h, "uninstall", dir), nil, &bytes.Buffer{}, "/bin/witherdb"); err == nil {
		t.Fatal("removed modified hook")
	}
	if !bytes.Equal(changed, read(t, p)) {
		t.Fatal("changed modified hook")
	}
	link := filepath.Join(temp(t), "linked")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := Run(argsFor(h, "install", link), nil, &bytes.Buffer{}, "/bin/witherdb"); err == nil {
		t.Fatal("followed symlink directory")
	}
	dir = temp(t)
	p = filepath.Join(dir, h.file)
	target := filepath.Join(temp(t), "settings.json")
	os.WriteFile(target, []byte(`{}`), 0600)
	os.Symlink(target, p)
	if err := Run(argsFor(h, "install", dir), nil, &bytes.Buffer{}, "/bin/witherdb"); err == nil {
		t.Fatal("followed symlink config")
	}
}

func TestBinaryUpgrade(t *testing.T) {
	h, _ := host("claude")
	dir := temp(t)
	call(t, argsFor(h, "install", dir), "/old/witherdb")
	call(t, argsFor(h, "install", dir), "/new/witherdb")
	config := string(read(t, filepath.Join(dir, h.file)))
	if strings.Contains(config, "/old/witherdb") || strings.Count(config, "/new/witherdb") != len(h.events) {
		t.Fatal(config)
	}
	call(t, argsFor(h, "uninstall", dir), "/new/witherdb")
}

func TestRecoverInterruptedTransaction(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "before", true: "after"}[changed], func(t *testing.T) {
			h, _ := host("claude")
			dir := temp(t)
			o := options{dir: dir}
			p := filepath.Join(dir, h.file)
			before := []byte(`{"user":true}`)
			os.WriteFile(p, before, 0600)
			m := desired(h, "/bin/witherdb", "", false)
			m.OwnedHooks = true
			config, _ := decodeObject(before)
			config["hooks"] = map[string]any{}
			for k, v := range m.Entries {
				object(config["hooks"])[k] = []any{v}
			}
			after, _ := json.Marshal(config)
			tx := transaction{Manifest: m, Action: "install", Before: digest(before, true), After: digest(after, true)}
			raw, _ := json.Marshal(tx)
			os.WriteFile(pendingPath(h, o), raw, 0600)
			if changed {
				os.WriteFile(p, after, 0600)
			}
			call(t, argsFor(h, "install", dir), "/bin/witherdb")
			if _, err := os.Stat(pendingPath(h, o)); !os.IsNotExist(err) {
				t.Fatal("pending journal remains")
			}
			call(t, argsFor(h, "uninstall", dir), "/bin/witherdb")
			got, _ := decodeObject(read(t, p))
			want, _ := decodeObject(before)
			if !reflect.DeepEqual(got, want) {
				t.Fatal(got)
			}
		})
	}
}

func TestShellCommandUsesAbsoluteBinaryWithoutEvaluation(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("POSIX shell unavailable")
	}
	dir := temp(t)
	exe := filepath.Join(dir, "a'$(touch BAD); binary")
	os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700)
	h, _ := host("claude")
	entry := desired(h, exe, "", true).Entries["PreToolUse"]
	command := str(object(object(entry)["hooks"].([]any)[0]), "command")
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	if string(out) != "hook\nclaude\npre\n" {
		t.Fatal(string(out))
	}
	if _, err := os.Stat(filepath.Join(dir, "BAD")); !os.IsNotExist(err) {
		t.Fatal("shell evaluated executable path")
	}
}

func TestCLIRejectsInvalidOptionsAndVersions(t *testing.T) {
	for _, args := range [][]string{{}, {"list", "extra"}, {"install"}, {"bogus", "claude"}, {"install", "bogus"}, {"install", "claude", "--dir", "relative"}, {"install", "claude", "--dir"}, {"install", "claude", "--trust"}, {"install", "opencode", "--host-version", "2.0.0"}, {"install", "pi", "--host-version", "0.1"}} {
		if err := Run(args, nil, &bytes.Buffer{}, "/bin/witherdb"); err == nil {
			t.Fatal("accepted", args)
		}
	}
	if err := Run([]string{"install", "claude", "--dir", temp(t)}, nil, &bytes.Buffer{}, "relative"); err == nil {
		t.Fatal("accepted relative binary")
	}
}

func TestPreserveEmptyConfigFields(t *testing.T) {
	for _, name := range []string{"claude", "cursor", "devin"} {
		h, _ := host(name)
		for _, original := range []string{`{}`, `{"hooks":{}}`, `{"hooks":{"PreToolUse":[]}}`} {
			t.Run(name+original, func(t *testing.T) {
				dir := temp(t)
				p := filepath.Join(dir, h.file)
				os.WriteFile(p, []byte(original), 0600)
				call(t, argsFor(h, "install", dir), "/bin/witherdb")
				call(t, argsFor(h, "uninstall", dir), "/bin/witherdb")
				got, err := decodeObject(read(t, p))
				if err != nil {
					t.Fatal(err)
				}
				want, _ := decodeObject([]byte(original))
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("got %#v want %#v", got, want)
				}
			})
		}
	}
}

func TestUninstallDoesNotRecreateDeletedConfig(t *testing.T) {
	h, _ := host("claude")
	dir := temp(t)
	p := filepath.Join(dir, h.file)
	os.WriteFile(p, []byte(`{"user":true}`), 0600)
	call(t, argsFor(h, "install", dir), "/bin/witherdb")
	os.Remove(p)
	call(t, argsFor(h, "uninstall", dir), "/bin/witherdb")
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("recreated deleted config")
	}
}

func TestInterruptedConflictAndDryRunPreserveFiles(t *testing.T) {
	h, _ := host("claude")
	dir := temp(t)
	o := options{dir: dir}
	p := filepath.Join(dir, h.file)
	content := []byte(`{"external":"edit"}`)
	os.WriteFile(p, content, 0600)
	tx := transaction{Manifest: desired(h, "/bin/witherdb", "", false), Action: "install", Before: digest([]byte(`{}`), true), After: digest([]byte(`{"hooks":{}}`), true)}
	raw, _ := json.Marshal(tx)
	os.WriteFile(pendingPath(h, o), raw, 0600)
	for _, args := range [][]string{argsFor(h, "install", dir), append(argsFor(h, "install", dir), "--dry-run")} {
		if err := Run(args, nil, &bytes.Buffer{}, "/bin/witherdb"); err == nil {
			t.Fatal("ignored conflict")
		}
		if !bytes.Equal(content, read(t, p)) || !bytes.Equal(raw, read(t, pendingPath(h, o))) {
			t.Fatal("modified conflict data")
		}
	}
}

func TestDryUninstallAndMissingDirectoryDoNotWrite(t *testing.T) {
	h, _ := host("claude")
	dir := filepath.Join(temp(t), "missing")
	call(t, argsFor(h, "uninstall", dir), "/bin/witherdb")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("uninstall created directory")
	}
	dir = temp(t)
	call(t, argsFor(h, "install", dir), "/bin/witherdb")
	p := filepath.Join(dir, h.file)
	before := read(t, p)
	call(t, append(argsFor(h, "uninstall", dir), "--dry-run"), "/bin/witherdb")
	if !bytes.Equal(before, read(t, p)) {
		t.Fatal("dry uninstall changed config")
	}
	lock := filepath.Join(dir, ".witherdb-claude.lock")
	os.Mkdir(lock, 0700)
	if err := Run(argsFor(h, "uninstall", dir), nil, &bytes.Buffer{}, "/bin/witherdb"); err == nil {
		t.Fatal("ignored installer lock")
	}
	if !bytes.Equal(before, read(t, p)) {
		t.Fatal("locked uninstall changed config")
	}
}

func TestGrokDiscoveryCannotLoadInstallerSidecars(t *testing.T) {
	h, _ := host("grok")
	dir := temp(t)
	call(t, argsFor(h, "install", dir), "/bin/witherdb")
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || filepath.Base(files[0]) != "witherdb.json" {
		t.Fatal("installer sidecars exposed to host hook discovery", files)
	}
}
