package piscope

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

type goModule struct {
	name, version, toolchain string
	require                  map[string]string
	replace                  map[string]string
}

var goVersion = regexp.MustCompile(`^1\.[0-9]+(?:\.[0-9]+)?$`)
var moduleVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?(?:\+incompatible)?$`)

// Go module syntax is intentionally bounded. Unknown directives/quoting, remote
// replacements, workspace mode and external local replacements remain warnings.
// No go command is executed to discover module state, so discovery cannot fetch
// a toolchain, run a project helper or consult the network.
func parseGoModule(source string) (goModule, error) {
	m := goModule{require: make(map[string]string), replace: make(map[string]string)}
	block := ""
	for _, line := range strings.Split(source, "\n") {
		line, _, _ = strings.Cut(line, "//")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if strings.ContainsAny(line, "\"`\\\x00\r") {
			return m, ErrUnknown
		}
		if len(f) == 1 && f[0] == ")" && block != "" {
			block = ""
			continue
		}
		directive := block
		if block == "" {
			directive, f = f[0], f[1:]
			if len(f) == 1 && f[0] == "(" {
				if directive != "require" && directive != "replace" && directive != "exclude" {
					return m, ErrUnknown
				}
				block = directive
				continue
			}
		}
		switch directive {
		case "module":
			if len(f) != 1 || m.name != "" || !modulePath(f[0]) {
				return m, ErrUnknown
			}
			m.name = f[0]
		case "go":
			if len(f) != 1 || m.version != "" || !goVersion.MatchString(f[0]) {
				return m, ErrUnknown
			}
			m.version = f[0]
		case "toolchain":
			if len(f) != 1 || m.toolchain != "" || !strings.HasPrefix(f[0], "go1.") {
				return m, ErrUnknown
			}
			m.toolchain = f[0]
		case "require", "exclude":
			if len(f) != 2 || !modulePath(f[0]) || !moduleVersion.MatchString(f[1]) {
				return m, ErrUnknown
			}
			if directive == "exclude" {
				return m, ErrUnknown
			}
			if _, ok := m.require[f[0]]; ok {
				return m, ErrUnknown
			}
			m.require[f[0]] = f[1]
		case "replace":
			// Version-specific replacements need the full module graph's MVS
			// semantics; keep the supported local form unambiguous.
			if len(f) != 3 || !modulePath(f[0]) || f[1] != "=>" || !strings.HasPrefix(f[2], "./") {
				return m, ErrUnknown
			}
			if _, ok := m.replace[f[0]]; ok {
				return m, ErrUnknown
			}
			m.replace[f[0]] = f[2]
		case "retract":
			// Retractions affect published-version selection, not an already
			// pinned local build. Support only the single-version form.
			if len(f) != 1 || !moduleVersion.MatchString(f[0]) {
				return m, ErrUnknown
			}
		default:
			return m, ErrUnknown
		}
	}
	if block != "" || m.name == "" || m.version == "" {
		return m, ErrUnknown
	}
	return m, nil
}

func modulePath(s string) bool {
	if s == "" || len(s) > 512 || strings.HasPrefix(s, "/") || strings.ContainsAny(s, "\\:@!()\x00") {
		return false
	}
	for _, c := range s {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("._~+-/", c)) {
			return false
		}
	}
	for _, part := range strings.Split(s, "/") {
		if part == "" || part == "." || part == ".." || part == ".git" {
			return false
		}
	}
	return true
}

func goProject(files map[string]string, dir string) (string, goModule, error) {
	name, ok := nearest(files, dir, "go.mod")
	if !ok {
		return "", goModule{}, ErrUnknown
	}
	for file := range files {
		if path.Base(file) == "go.work" {
			return "", goModule{}, ErrUnknown
		}
	}
	m, err := parseGoModule(files[name])
	if err != nil {
		return "", m, err
	}
	for _, relative := range m.replace {
		if !localReference(name, relative) {
			return "", m, ErrUnknown
		}
		if _, ok := files[path.Join(path.Dir(name), relative, "go.mod")]; !ok {
			return "", m, ErrUnknown
		}
	}
	return name, m, nil
}

func escapedModule(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c >= 'A' && c <= 'Z' {
			b.WriteByte('!')
			b.WriteRune(c + ('a' - 'A'))
		} else {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// Pinned Go module versions follow semantic version order, including numeric
// prerelease identifiers and pseudo versions. Build metadata has no precedence.
func compareModuleVersion(a, b string) int {
	a, _, _ = strings.Cut(strings.TrimPrefix(a, "v"), "+")
	b, _, _ = strings.Cut(strings.TrimPrefix(b, "v"), "+")
	ac, ap, _ := strings.Cut(a, "-")
	bc, bp, _ := strings.Cut(b, "-")
	aa, ba := strings.Split(ac, "."), strings.Split(bc, ".")
	for i := 0; i < len(aa) && i < len(ba); i++ {
		an, ae := strconv.ParseUint(aa[i], 10, 64)
		bn, be := strconv.ParseUint(ba[i], 10, 64)
		if ae != nil || be != nil {
			return strings.Compare(a, b)
		}
		if an < bn {
			return -1
		}
		if an > bn {
			return 1
		}
	}
	if ap == "" && bp != "" {
		return 1
	}
	if bp == "" && ap != "" {
		return -1
	}
	aa, ba = strings.Split(ap, "."), strings.Split(bp, ".")
	for i := 0; i < len(aa) && i < len(ba); i++ {
		if aa[i] == ba[i] {
			continue
		}
		an, ae := strconv.ParseUint(aa[i], 10, 64)
		bn, be := strconv.ParseUint(ba[i], 10, 64)
		if ae == nil && be == nil {
			if an < bn {
				return -1
			}
			return 1
		}
		if ae == nil {
			return -1
		}
		if be == nil {
			return 1
		}
		return strings.Compare(aa[i], ba[i])
	}
	if len(aa) < len(ba) {
		return -1
	}
	if len(aa) > len(ba) {
		return 1
	}
	return 0
}
