package piscope

import (
	"context"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

var pythonLibrary = regexp.MustCompile(`^python3\.[0-9]+$`)

func pythonSyntaxEnvironment(ctx context.Context, h hash.Hash, root, dir, executable string, files map[string]string, plan Plan) bool {
	for _, key := range []string{"PYTHONPATH", "PYTHONHOME", "PYTHONPYCACHEPREFIX", "PYTHONSTARTUP", "PYTHONINSPECT", "PYTHONEXECUTABLE", "PYTHONPLATLIBDIR", "PYTHONWARNINGS", "__PYVENV_LAUNCHER__"} {
		if os.Getenv(key) != "" {
			return false
		}
	}
	physical, err := filepath.EvalSymlinks(executable)
	if err != nil || !envFile(ctx, h, executable, true) {
		return false
	}
	prefix := filepath.Dir(filepath.Dir(physical))
	entries, err := os.ReadDir(filepath.Join(prefix, "lib"))
	if err != nil || len(entries) > 64 {
		return false
	}
	lib, version := "", ""
	for _, entry := range entries {
		if entry.IsDir() && pythonLibrary.MatchString(entry.Name()) {
			candidate := filepath.Join(prefix, "lib", entry.Name())
			if absent(filepath.Join(candidate, "py_compile.py")) {
				continue
			}
			if lib != "" {
				return false
			}
			lib, version = candidate, entry.Name()
		}
	}
	if lib == "" {
		return false
	}
	// An ordinary -m invocation imports site first. Restrict it to a clean
	// venv whose own config disables both system and user site packages. An
	// isolated -I -S invocation can safely use an ordinary installation.
	venv := filepath.Dir(filepath.Dir(executable))
	cfg, cfgerr := smallFile(filepath.Join(venv, "pyvenv.cfg"))
	isolated, noSite := false, false
	for _, arg := range plan.argv[1:] {
		if arg == "-I" {
			isolated = true
		}
		if arg == "-S" {
			noSite = true
		}
		if arg == "-m" {
			break
		}
	}
	if cfgerr == nil {
		if !venvHomeClosed(string(cfg), physical, lib, version) || !envFile(ctx, h, filepath.Join(venv, "pyvenv.cfg"), false) {
			return false
		}
	} else if !absent(filepath.Join(venv, "pyvenv.cfg")) {
		return false
	}
	if !(isolated && noSite) {
		if cfgerr != nil || !venvConfigClosed(string(cfg)) {
			return false
		}
		if !closedSite(filepath.Join(venv, "lib", version, "site-packages")) {
			return false
		}
		if !closedSite(lib) {
			return false
		}
	}
	if !absent(filepath.Join(prefix, "lib", strings.ReplaceAll(version, ".", "")+".zip")) {
		return false
	}
	if !absent(physical+"._pth") || !absent(filepath.Join(filepath.Dir(physical), version+"._pth")) {
		return false
	}
	// py_compile and its imports are ordinary stdlib modules. Prevent cwd files
	// from replacing them before Python compiles the requested source.
	stdlib, err := os.ReadDir(lib)
	if err != nil || len(stdlib) > 1024 {
		return false
	}
	modules := make(map[string]bool)
	for _, entry := range stdlib {
		name := entry.Name()
		if entry.IsDir() {
			modules[name] = true
		} else if strings.HasSuffix(name, ".py") {
			modules[strings.TrimSuffix(name, ".py")] = true
		}
	}
	for name := range files {
		if isolated {
			break
		}
		relative, err := filepath.Rel(filepath.FromSlash(dir), filepath.FromSlash(name))
		if err != nil || !filepath.IsLocal(relative) {
			continue
		}
		first := strings.Split(filepath.ToSlash(relative), "/")[0]
		module := strings.Split(first, ".")[0]
		if modules[module] {
			return false
		}
		if path.Base(name) == "sitecustomize.py" || path.Base(name) == "usercustomize.py" {
			return false
		}
	}
	if !envTree(ctx, h, lib, nil, nil, func(name string, _ bool) bool {
		for _, part := range strings.Split(name, "/") {
			if part == "site-packages" || part == "test" || part == "tests" || strings.HasPrefix(part, "config-") {
				return false
			}
		}
		return true
	}) {
		return false
	}
	// Framework Python's shared runtime sits beside lib; Unix installations
	// normally keep libpython in lib. Bind every matching runtime, not a version
	// string or a timestamp. Unknown layouts conservatively return no evidence.
	if !absent(filepath.Join(prefix, "Python")) && !envFile(ctx, h, filepath.Join(prefix, "Python"), true) {
		return false
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "libpython") && !envFile(ctx, h, filepath.Join(prefix, "lib", entry.Name()), true) {
			return false
		}
	}
	return true
}

func venvHomeClosed(source, physical, lib, version string) bool {
	seen := make(map[string]bool)
	home := ""
	for _, line := range strings.Split(source, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			if strings.TrimSpace(line) != "" {
				return false
			}
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if seen[key] {
			return false
		}
		seen[key] = true
		switch key {
		case "home":
			home = value
		case "include-system-site-packages", "version", "executable", "command", "prompt":
		default:
			return false
		}
	}
	if !filepath.IsAbs(home) {
		return false
	}
	executable, err := filepath.EvalSymlinks(filepath.Join(home, filepath.Base(physical)))
	if err != nil || executable != physical {
		return false
	}
	otherLib := filepath.Join(filepath.Dir(home), "lib", version)
	if !absent(filepath.Join(otherLib, "os.py")) {
		p, err := filepath.EvalSymlinks(otherLib)
		if err != nil || p != lib {
			return false
		}
	}
	return absent(filepath.Join(filepath.Dir(home), "lib", strings.ReplaceAll(version, ".", "")+".zip"))
}

func venvConfigClosed(source string) bool {
	found := false
	for _, line := range strings.Split(source, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.TrimSpace(key) == "include-system-site-packages" {
			if found || strings.TrimSpace(value) != "false" {
				return false
			}
			found = true
		}
	}
	return found
}

func closedSite(dir string) bool {
	f, err := openRoot(dir)
	if err != nil {
		return absent(dir)
	}
	defer f.Close()
	entries, err := f.ReadDir(1025)
	if err != nil && err != io.EOF || len(entries) > 1024 {
		return false
	}
	for _, entry := range entries {
		name := strings.ToLower(entry.Name())
		if strings.HasSuffix(name, ".pth") || strings.HasPrefix(name, "sitecustomize.") || strings.HasPrefix(name, "usercustomize.") || name == "sitecustomize" || name == "usercustomize" {
			return false
		}
	}
	return true
}
