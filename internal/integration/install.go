package integration

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed pi.tmpl
var piTemplate string

//go:embed opencode.tmpl
var opencodeTemplate string

//go:embed invoke.tmpl
var invokeTemplate string

type manifest struct {
	Version      int             `json:"version"`
	Host         string          `json:"host"`
	HostVersion  string          `json:"host_version,omitempty"`
	Executable   string          `json:"executable"`
	Entries      map[string]any  `json:"entries,omitempty"`
	Content      string          `json:"content,omitempty"`
	Created      bool            `json:"created"`
	OwnedVersion bool            `json:"owned_version,omitempty"`
	OwnedHooks   bool            `json:"owned_hooks,omitempty"`
	EmptyEvents  map[string]bool `json:"empty_events,omitempty"`
}

type options struct {
	dir, version string
	dry          bool
}

type transaction struct {
	Manifest manifest `json:"manifest"`
	Action   string   `json:"action"`
	Before   string   `json:"before"`
	After    string   `json:"after"`
}

func digest(data []byte, exists bool) string {
	if !exists {
		return "absent"
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func pendingPath(h hostSpec, o options) string {
	return filepath.Join(o.dir, ".witherdb-"+h.name+".pending")
}

func recoverTransaction(h hostSpec, o options) error {
	p := pendingPath(h, o)
	if err := safePath(p); err != nil {
		return err
	}
	data, _, exists, err := readFile(p)
	if err != nil || !exists {
		return err
	}
	if o.dry {
		return fmt.Errorf("interrupted integration transaction; rerun without --dry-run to recover")
	}
	if _, err := decodeObject(data); err != nil {
		return err
	}
	var tx transaction
	if err := json.Unmarshal(data, &tx); err != nil {
		return err
	}
	if tx.Manifest.Version != 1 || tx.Manifest.Host != h.name || (tx.Action != "install" && tx.Action != "uninstall") {
		return fmt.Errorf("invalid pending integration transaction")
	}
	artifact, _, present, err := readFile(filepath.Join(o.dir, filepath.FromSlash(h.file)))
	if err != nil {
		return err
	}
	current := digest(artifact, present)
	if current == tx.After {
		if err := finishTransaction(h, o, tx); err != nil {
			return err
		}
	} else if current != tx.Before {
		return fmt.Errorf("interrupted installation conflicts with modified host config; preserve pending transaction and backups for recovery")
	}
	return os.Remove(p)
}

func finishTransaction(h hostSpec, o options, tx transaction) error {
	if tx.Action == "uninstall" {
		err := os.Remove(manifestPath(h, o))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	raw, err := json.MarshalIndent(tx.Manifest, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(manifestPath(h, o), append(raw, '\n'), 0600, false)
}

// Run manages host configuration only; it never launches the host or changes trust.
func Run(args []string, in io.Reader, out io.Writer, executable string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: integration list | install|uninstall|status <host> [--dir PATH] [--dry-run] [--host-version VERSION]")
	}
	if args[0] == "list" {
		if len(args) != 1 {
			return fmt.Errorf("integration list takes no arguments")
		}
		for _, h := range hosts {
			if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", h.name, h.protocol, h.limitation); err != nil {
				return err
			}
		}
		return nil
	}
	if args[0] != "install" && args[0] != "uninstall" && args[0] != "status" {
		return fmt.Errorf("unknown integration command %q", args[0])
	}
	if len(args) < 2 {
		return fmt.Errorf("host is required")
	}
	h, err := host(args[1])
	if err != nil {
		return err
	}
	var o options
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--dry-run":
			o.dry = true
		case "--dir", "--host-version":
			flag := args[i]
			i++
			if i == len(args) || args[i] == "" {
				return fmt.Errorf("%s requires a value", flag)
			}
			if flag == "--dir" {
				o.dir = args[i]
			} else {
				o.version = args[i]
			}
		default:
			return fmt.Errorf("unknown option %q", args[i])
		}
	}
	if o.dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		o.dir = h.path(home)
		if h.name == "devin" {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			o.dir = filepath.Join(cwd, ".devin")
		}
	}
	if !filepath.IsAbs(o.dir) {
		return fmt.Errorf("--dir must be an absolute host configuration directory")
	}
	o.dir = filepath.Clean(o.dir)
	if err := safePath(o.dir); err != nil {
		return err
	}
	if args[0] == "status" {
		return status(h, o, out)
	}
	if runtime.GOOS == "windows" {
		return fmt.Errorf("Windows installation is unsupported; command quoting targets POSIX shells")
	}
	if args[0] == "install" {
		if !filepath.IsAbs(executable) || !utf8.ValidString(executable) || strings.IndexFunc(executable, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return fmt.Errorf("executable must be an absolute path without control characters")
		}
		if h.name == "pi" && o.version != "1.10.0" {
			return fmt.Errorf("Pi requires --host-version 1.10.0; other versions are unverified")
		}
		if h.name == "opencode" && o.version != "1.2.27" {
			return fmt.Errorf("OpenCode requires --host-version 1.2.27; v2 and other versions are unsupported")
		}
		if o.version != "" && h.name != "pi" && h.name != "opencode" {
			return fmt.Errorf("%s release %q is unverified; omit --host-version to target the documented hook schema and verify in the host", h.name, o.version)
		}
	}
	if o.dry {
		return change(h, o, args[0], executable, out)
	}
	if args[0] == "uninstall" {
		if _, err := os.Stat(o.dir); errors.Is(err, os.ErrNotExist) {
			_, err = fmt.Fprintln(out, "not installed; no files changed")
			return err
		} else if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(o.dir, 0700); err != nil {
		return err
	}
	lock := filepath.Join(o.dir, ".witherdb-"+h.name+".lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		return fmt.Errorf("acquire integration lock (remove only after confirming no installer runs): %w", err)
	}
	defer os.Remove(lock)
	return change(h, o, args[0], executable, out)
}

func manifestPath(h hostSpec, o options) string {
	return filepath.Join(o.dir, ".witherdb-"+h.name+".state")
}
func readManifest(h hostSpec, o options) (*manifest, error) {
	p := manifestPath(h, o)
	if err := safePath(p); err != nil {
		return nil, err
	}
	data, _, exists, err := readFile(p)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	if _, err := decodeObject(data); err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m.Version != 1 || m.Host != h.name {
		return nil, fmt.Errorf("unsupported integration manifest")
	}
	// UseNumber matches the config decoder so owned entries compare consistently.
	var normalized map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&normalized); err != nil {
		return nil, err
	}
	m.Entries = object(normalized["entries"])
	return &m, nil
}

func desired(h hostSpec, exe, version string, created bool) manifest {
	m := manifest{Version: 1, Host: h.name, HostVersion: version, Executable: exe, Created: created, Entries: map[string]any{}}
	if h.name == "pi" || h.name == "opencode" {
		template := piTemplate
		if h.name == "opencode" {
			template = opencodeTemplate
		}
		s, _ := json.Marshal(exe)
		m.Entries = nil
		m.Content = strings.ReplaceAll(strings.ReplaceAll(template, "__EXECUTABLE__", string(s)), "__INVOKE__", invokeTemplate)
		return m
	}
	for event, phase := range h.events {
		handler := map[string]any{"command": shellQuote(exe) + " hook " + h.name + " " + phase}
		var entry any = handler
		if h.grouped {
			handler["type"] = "command"
			entry = map[string]any{"hooks": []any{handler}}
		}
		m.Entries[event] = entry
	}
	return m
}
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func change(h hostSpec, o options, action, exe string, out io.Writer) error {
	p := filepath.Join(o.dir, filepath.FromSlash(h.file))
	if err := safePath(p); err != nil {
		return err
	}
	if err := recoverTransaction(h, o); err != nil {
		return err
	}
	old, err := readManifest(h, o)
	if err != nil {
		return err
	}
	data, mode, exists, err := readFile(p)
	if err != nil {
		return err
	}
	if action == "uninstall" && old == nil {
		_, err := fmt.Fprintln(out, "not installed; no files changed")
		return err
	}
	next := desired(h, exe, o.version, !exists)
	if old != nil {
		next.Created = old.Created
		next.OwnedVersion = old.OwnedVersion
		next.OwnedHooks = old.OwnedHooks
		next.EmptyEvents = old.EmptyEvents
	}
	var updated []byte
	remove := false
	if h.name == "pi" || h.name == "opencode" {
		if exists && (old == nil || string(data) != old.Content) {
			return fmt.Errorf("refusing to overwrite or remove unowned/modified plugin %s", p)
		}
		if action == "install" {
			updated = []byte(next.Content)
		} else {
			remove = true
		}
	} else {
		config := map[string]any{}
		if exists {
			config, err = decodeObject(data)
			if err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
		}
		target := config
		if h.nested {
			if v, ok := config["hooks"]; ok {
				target = object(v)
				if target == nil {
					return fmt.Errorf("hooks must be an object")
				}
			} else {
				target = map[string]any{}
				if action == "install" && old == nil {
					next.OwnedHooks = true
				}
				config["hooks"] = target
			}
		}
		if h.versioned {
			if v, ok := config["version"]; ok && v != json.Number("1") {
				return fmt.Errorf("unsupported %s hook schema version %v", h.name, v)
			}
			if action == "install" {
				if _, exists := config["version"]; !exists && old == nil {
					next.OwnedVersion = true
				}
				config["version"] = json.Number("1")
			}
		}
		if old != nil {
			if err := removeEntries(target, old.Entries, old.EmptyEvents); err != nil {
				return err
			}
		}
		if action == "install" {
			for event, entry := range next.Entries {
				var a []any
				if v, ok := target[event]; ok {
					a, ok = v.([]any)
					if !ok {
						return fmt.Errorf("event %s must be an array", event)
					}
				}
				if old == nil && a != nil && len(a) == 0 {
					if next.EmptyEvents == nil {
						next.EmptyEvents = map[string]bool{}
					}
					next.EmptyEvents[event] = true
				}
				// Never adopt preexisting hooks without an ownership manifest.
				if old == nil {
					for _, v := range a {
						if reflect.DeepEqual(v, entry) {
							return fmt.Errorf("matching unowned hook for %s; inspect config before installing", event)
						}
					}
				}
				target[event] = append(a, entry)
			}
		}
		if action == "uninstall" && old.OwnedVersion && config["version"] == json.Number("1") {
			delete(config, "version")
		}
		if len(target) == 0 && h.nested && action == "uninstall" && old.OwnedHooks {
			delete(config, "hooks")
		}
		if action == "uninstall" && old.Created && emptyConfig(h, config) {
			remove = true
		} else {
			updated, err = json.MarshalIndent(config, "", "  ")
			if err != nil {
				return err
			}
			updated = append(updated, '\n')
		}
	}
	if action == "uninstall" && !exists {
		remove = true
	}
	if action == "install" && old != nil && bytes.Equal(data, updated) && reflect.DeepEqual(old.Entries, next.Entries) && old.Content == next.Content && old.Executable == next.Executable && old.HostVersion == next.HostVersion {
		_, err := fmt.Fprintln(out, "already installed; enforcement unverified")
		return err
	}
	if o.dry {
		_, err := fmt.Fprintf(out, "dry-run: would %s %s at %s; no files changed; enforcement unverified\n", action, h.name, p)
		return err
	}
	tx := transaction{Manifest: next, Action: action, Before: digest(data, exists), After: digest(updated, !remove)}
	raw, err := json.MarshalIndent(tx, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(pendingPath(h, o), append(raw, '\n'), 0600, false); err != nil {
		return err
	}
	if remove {
		if exists {
			if err := backup(p, data, mode); err != nil {
				return err
			}
			if err := os.Remove(p); err != nil {
				return err
			}
		}
	} else if !bytes.Equal(data, updated) {
		if err := writeFile(p, updated, mode, exists); err != nil {
			return err
		}
	}
	if err := finishTransaction(h, o, tx); err != nil {
		return err
	}
	if err := os.Remove(pendingPath(h, o)); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s %s at %s; host version/enforcement unverified; review host trust and permissions\n", action, h.name, p)
	return err
}

func emptyConfig(h hostSpec, m map[string]any) bool {
	if len(m) == 0 {
		return true
	}
	return h.versioned && len(m) == 1 && m["version"] == json.Number("1")
}
func removeEntries(target map[string]any, entries map[string]any, empty map[string]bool) error {
	for event, entry := range entries {
		v, ok := target[event]
		if !ok {
			continue
		}
		a, ok := v.([]any)
		if !ok {
			return fmt.Errorf("event %s must be an array", event)
		}
		index := -1
		for i, item := range a {
			if reflect.DeepEqual(item, entry) {
				if index >= 0 {
					return fmt.Errorf("duplicate owned hooks for %s; inspect config", event)
				}
				index = i
			}
		}
		if index < 0 {
			return fmt.Errorf("owned hook %s was modified; refusing to remove it", event)
		}
		a = append(a[:index], a[index+1:]...)
		if len(a) == 0 && !empty[event] {
			delete(target, event)
		} else {
			target[event] = a
		}
	}
	return nil
}

func status(h hostSpec, o options, out io.Writer) error {
	m, err := readManifest(h, o)
	if err != nil {
		return err
	}
	state := "not installed"
	pending := false
	if err := safePath(pendingPath(h, o)); err != nil {
		return err
	}
	if _, _, exists, err := readFile(pendingPath(h, o)); err != nil {
		return err
	} else {
		pending = exists
	}
	if m != nil {
		p := filepath.Join(o.dir, filepath.FromSlash(h.file))
		if err := safePath(p); err != nil {
			return err
		}
		data, _, exists, err := readFile(p)
		if err != nil {
			return err
		}
		state = "configured"
		if !exists {
			state = "incomplete"
		} else if m.Content != "" {
			if string(data) != m.Content {
				state = "modified"
			}
		} else {
			config, err := decodeObject(data)
			if err != nil {
				return err
			}
			if h.versioned && config["version"] != json.Number("1") {
				return fmt.Errorf("unsupported %s hook schema version %v", h.name, config["version"])
			}
			if h.nested {
				config = object(config["hooks"])
			}
			for event, entry := range m.Entries {
				found := 0
				if a, ok := config[event].([]any); ok {
					for _, v := range a {
						if reflect.DeepEqual(v, entry) {
							found++
						}
					}
				}
				if found != 1 {
					state = "modified"
				}
			}
		}
	}
	if pending {
		state = "incomplete"
	}
	phases := map[string]bool{}
	for _, p := range h.events {
		phases[p] = true
	}
	if h.name == "pi" {
		for _, p := range []string{"start", "end", "pre", "post", "failure"} {
			phases[p] = true
		}
	}
	if h.name == "opencode" {
		for _, p := range []string{"start", "end", "pre", "post", "failure", "substart", "subend"} {
			phases[p] = true
		}
	}
	supported := []string{}
	for p := range phases {
		supported = append(supported, p)
	}
	sort.Strings(supported)
	return json.NewEncoder(out).Encode(map[string]any{"host": h.name, "state": state, "directory": o.dir, "protocol": h.protocol, "phases": supported, "limitations": h.limitation, "host_version_verified": false, "enforcement_verified": false, "pending_transaction": pending})
}

func safePath(p string) error {
	for cur := filepath.Clean(p); ; cur = filepath.Dir(cur) {
		st, err := os.Lstat(cur)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && st.Mode()&os.ModeSymlink != 0 && !(runtime.GOOS == "darwin" && (cur == "/var" || cur == "/tmp" || cur == "/etc")) {
			return fmt.Errorf("refusing symlink path %s", cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
	}
	return nil
}
func readFile(p string) ([]byte, os.FileMode, bool, error) {
	st, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0600, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, false, fmt.Errorf("not a regular file: %s", p)
	}
	if st.Size() > 1<<20 {
		return nil, 0, false, fmt.Errorf("config exceeds 1 MiB")
	}
	b, err := os.ReadFile(p)
	return b, st.Mode().Perm(), true, err
}
func backup(p string, data []byte, mode os.FileMode) error {
	dir := filepath.Join(filepath.Dir(p), ".witherdb-backups")
	if err := safePath(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, filepath.Base(p)+"."+time.Now().UTC().Format("20060102T150405.000000000")), os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Sync()
}
func writeFile(p string, data []byte, mode os.FileMode, save bool) error {
	if err := safePath(p); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	if save {
		old, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := backup(p, old, mode); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".witherdb-write-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
