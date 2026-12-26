package piscope

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const CompilerBudget = 1400 * time.Millisecond

var toolchainLimits = limits{entries: 32768, depth: 48, file: 96 << 20, total: 384 << 20, duration: CompilerBudget}

// EnvironmentAt binds the invoking process's tools, dependencies and environment
// to a physical project root. It never runs project code, a shell, a package
// manager or even a tool's --version command. Empty means unknown, never veto.
// Toolchain and dependency scans share one deadline, checked between reads.
// As with Snapshot, a stalled kernel filesystem read cannot be preempted.
// Environment intentionally remains the compatibility entry point for pytest;
// compiler families require EnvironmentAt's root-aware dependency evidence.
func EnvironmentAt(ctx context.Context, root, dir, action string) string {
	plan := Analyze(action)
	if !plan.Eligible || ctx.Err() != nil {
		return ""
	}
	if plan.Family == FamilyPytest {
		return Environment(action)
	}
	ctx, cancel := context.WithTimeout(ctx, CompilerBudget)
	defer cancel()
	local, files, err := compilerSnapshot(ctx, root, dir, plan)
	if err != nil {
		return ""
	}
	h := sha256.New()
	writeString(h, "pi-compiler-environment-v1")
	writeString(h, local)
	writeString(h, runtime.GOOS+"/"+runtime.GOARCH)
	if !compilerEnvironment(h) {
		return ""
	}
	executable, ok := resolveExecutable(root, dir, plan.argv[0])
	if !ok {
		return ""
	}
	switch plan.Family {
	case FamilyGoSyntax:
		physical, err := filepath.EvalSymlinks(executable)
		ok = err == nil && filepath.Base(physical) == "gofmt" && envFile(ctx, h, executable, true)
	case FamilyGo:
		ok = goEnvironment(ctx, h, root, dir, executable, files, plan)
	case FamilyTypeScript:
		ok = typeScriptEnvironment(ctx, h, root, dir, executable)
	case FamilyPythonSyntax:
		ok = pythonSyntaxEnvironment(ctx, h, root, dir, executable, files, plan)
	default:
		ok = false
	}
	if !ok || ctx.Err() != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func compilerEnvironment(h hash.Hash) bool {
	for _, key := range []string{"BASH_ENV", "ENV", "CDPATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH", "DYLD_FRAMEWORK_PATH"} {
		if os.Getenv(key) != "" {
			return false
		}
	}
	vars := os.Environ()
	sort.Strings(vars)
	for _, pair := range vars {
		if strings.HasPrefix(pair, "BASH_FUNC_") {
			return false
		}
		writeString(h, pair)
	}
	return true
}

func resolveExecutable(root, dir, name string) (string, bool) {
	if strings.Contains(name, "/") {
		if !filepath.IsLocal(name) {
			return "", false
		}
		return filepath.Join(root, dir, name), true
	}
	// A relative PATH entry resolves against the shell's working directory,
	// which need not be the daemon's. Never guess that relationship.
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(entry) {
			return "", false
		}
	}
	executable, err := exec.LookPath(name)
	return executable, err == nil && filepath.IsAbs(executable)
}

func envFile(ctx context.Context, h hash.Hash, name string, native bool) bool {
	physical, err := filepath.EvalSymlinks(name)
	if err != nil || !filepath.IsAbs(physical) {
		return false
	}
	return bindEnvironmentFile(ctx, h, name, physical, native)
}

func bindEnvironmentFile(ctx context.Context, h hash.Hash, name, physical string, native bool) bool {
	dir, err := openRoot(filepath.Dir(physical))
	if err != nil {
		return false
	}
	defer dir.Close()
	f, err := openChild(dir, filepath.Base(physical), false)
	if err != nil {
		return false
	}
	defer f.Close()
	if native {
		var magic [4]byte
		if _, err := io.ReadFull(f, magic[:]); err != nil {
			return false
		}
		// ELF, Mach-O (both byte orders), and universal Mach-O binaries.
		m := string(magic[:])
		if m != "\x7fELF" && m != "\xcf\xfa\xed\xfe" && m != "\xfe\xed\xfa\xcf" && m != "\xca\xfe\xba\xbe" && m != "\xbe\xba\xfe\xca" && m != "\xce\xfa\xed\xfe" {
			return false
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return false
		}
	}
	writeString(h, name)
	writeString(h, physical)
	s := scan{ctx: ctx, budget: toolchainLimits, digest: h, buffer: make([]byte, 32<<10)}
	return s.walk(f, "tool", 0) == nil
}

func envTree(ctx context.Context, h hash.Hash, root string, files map[string]string, selected func(string) bool, include func(string, bool) bool) bool {
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	digest, err := captureSelected(ctx, physical, ".", toolchainLimits, files, selected, include, nil)
	if err != nil {
		return false
	}
	writeString(h, root)
	writeString(h, physical)
	writeString(h, digest)
	return true
}

func absent(name string) bool { _, err := os.Lstat(name); return os.IsNotExist(err) }

func noAncestor(root string, names ...string) bool {
	for parent := filepath.Dir(root); ; parent = filepath.Dir(parent) {
		for _, name := range names {
			if !absent(filepath.Join(parent, name)) {
				return false
			}
		}
		if filepath.Dir(parent) == parent {
			return true
		}
	}
}

func goEnvironment(ctx context.Context, h hash.Hash, root, dir, executable string, files map[string]string, plan Plan) bool {
	for _, key := range []string{"GOFLAGS", "GOEXPERIMENT", "GODEBUG", "GOCACHEPROG", "GOTMPDIR"} {
		if os.Getenv(key) != "" {
			return false
		}
	}
	if value := os.Getenv("GOTOOLCHAIN"); value != "" && value != "auto" && value != "local" {
		return false
	}
	if value := os.Getenv("GO111MODULE"); value != "" && value != "on" {
		return false
	}
	if value := os.Getenv("GOFIPS140"); value != "" && value != "off" {
		return false
	}
	if value := os.Getenv("GOWORK"); value != "" && value != "off" {
		return false
	}
	if !noAncestor(root, "go.work") {
		return false
	}
	if value := os.Getenv("GOENV"); value != "off" {
		if value != "" {
			return false
		}
		config, err := os.UserConfigDir()
		if err != nil || !absent(filepath.Join(config, "go", "env")) {
			return false
		}
	}
	physical, err := filepath.EvalSymlinks(executable)
	if err != nil || filepath.Base(physical) != "go" || !envFile(ctx, h, executable, true) {
		return false
	}
	goroot := filepath.Dir(filepath.Dir(physical))
	if value := os.Getenv("GOROOT"); value != "" {
		p, err := filepath.EvalSymlinks(value)
		if err != nil || p != goroot {
			return false
		}
	}
	if !envTree(ctx, h, goroot, nil, nil, goToolchainInput) {
		return false
	}
	if defaults, err := smallFile(filepath.Join(goroot, "go.env")); err == nil {
		for _, line := range strings.Split(string(defaults), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				return false
			}
			if key != "GOPROXY" && key != "GOSUMDB" && !(key == "GOTOOLCHAIN" && (value == "auto" || value == "local")) {
				return false
			}
		}
	} else if !absent(filepath.Join(goroot, "go.env")) {
		return false
	}
	version, err := smallFile(filepath.Join(goroot, "VERSION"))
	if err != nil {
		return false
	}
	versions := strings.Fields(string(version))
	if len(versions) == 0 {
		return false
	}
	installed := strings.TrimPrefix(versions[0], "go")
	modfile, mod, err := goProject(files, dir)
	if err != nil || !supportedGoVersion(installed, mod) {
		return false
	}
	if os.Getenv("CGO_ENABLED") != "0" {
		if os.Getenv("CGO_ENABLED") != "" && os.Getenv("CGO_ENABLED") != "1" {
			return false
		}
		for _, arg := range plan.argv {
			if arg == "-race" {
				return false
			}
		}
		for name, source := range files {
			if strings.HasSuffix(name, ".go") && (strings.Contains(source, `"net"`) || strings.Contains(source, `"os/user"`) || strings.Contains(source, `"runtime/cgo"`)) {
				return false
			}
			for _, imp := range goImportPaths(source) {
				if imp == "C" {
					return false
				}
			}
		}
	}
	return goDependencies(ctx, h, root, modfile, mod, files, goroot)
}

func supportedGoVersion(installed string, mod goModule) bool {
	normalize := func(s string) string {
		if len(strings.Split(s, ".")) == 2 {
			s += ".0"
		}
		return "v" + s
	}
	if !moduleVersion.MatchString(normalize(installed)) || compareModuleVersion(normalize(installed), normalize(mod.version)) < 0 {
		return false
	}
	if mod.toolchain != "" && compareModuleVersion(normalize(installed), normalize(strings.TrimPrefix(mod.toolchain, "go"))) < 0 {
		return false
	}
	return true
}

func goToolchainInput(name string, directory bool) bool {
	parts := strings.Split(name, "/")
	for _, part := range parts {
		if part == "testdata" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	if strings.HasSuffix(name, "_test.go") {
		return false
	}
	switch parts[0] {
	case "VERSION", "go.env":
		return true
	case "bin":
		return directory || name == "bin/go"
	case "pkg":
		return true
	case "src":
		return len(parts) == 1 || parts[1] != "cmd"
	}
	return false
}

func goDependencies(ctx context.Context, h hash.Hash, root, modfile string, main goModule, files map[string]string, goroot string) bool {
	base := path.Dir(modfile)
	if _, vendored := files[path.Join(base, "vendor/modules.txt")]; vendored {
		version := main.version
		if len(strings.Split(version, ".")) == 2 {
			version += ".0"
		}
		if compareModuleVersion("v"+version, "v1.14.0") < 0 {
			return false
		}
		return goImportsLocal(files, main, base, nil, goroot, true)
	}
	cache := os.Getenv("GOMODCACHE")
	if cache == "" {
		gopath := os.Getenv("GOPATH")
		if gopath == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return false
			}
			gopath = filepath.Join(home, "go")
		}
		parts := filepath.SplitList(gopath)
		if len(parts) != 1 || !filepath.IsAbs(parts[0]) {
			return false
		}
		cache = filepath.Join(parts[0], "pkg", "mod")
	}
	if !filepath.IsAbs(cache) {
		return false
	}
	selected := make(map[string]string)
	for module, version := range main.require {
		selected[module] = version
	}
	cacheResolved := false
	seen := make(map[string]string)
	all := make(map[string]map[string]string)
	retained := 0
	for round := 0; round < 256; round++ {
		var pending []string
		for name, version := range selected {
			if seen[name] != version {
				pending = append(pending, name)
			}
		}
		if len(pending) == 0 {
			return goImportsLocal(files, main, base, all, goroot, false)
		}
		sort.Strings(pending)
		for _, module := range pending {
			if len(selected) > 256 || ctx.Err() != nil {
				return false
			}
			version := selected[module]
			dependency := make(map[string]string)
			if relative, ok := main.replace[module]; ok {
				prefix := path.Join(base, relative)
				for name, source := range files {
					if strings.HasPrefix(name, prefix+"/") {
						dependency[strings.TrimPrefix(name, prefix+"/")] = source
					}
				}
			} else {
				if !cacheResolved {
					var err error
					cache, err = filepath.EvalSymlinks(cache)
					if err != nil {
						return false
					}
					cacheResolved = true
				}
				location := filepath.Join(cache, filepath.FromSlash(escapedModule(module)+"@"+escapedModule(version)))
				// The cache root is explicit, but a module entry may not redirect
				// traversal elsewhere. Reject links instead of scanning a target.
				digest, err := captureSelected(ctx, location, ".", toolchainLimits, dependency, compilerFile, nil, nil)
				if err != nil {
					return false
				}
				writeString(h, location)
				writeString(h, digest)
				metadata := filepath.Join(cache, "cache", "download", filepath.FromSlash(escapedModule(module)), "@v", escapedModule(version))
				if !bindEnvironmentFile(ctx, h, metadata+".mod", metadata+".mod", false) || !bindEnvironmentFile(ctx, h, metadata+".ziphash", metadata+".ziphash", false) {
					return false
				}
			}
			if goSources(ctx, dependency) != nil {
				return false
			}
			for _, source := range dependency {
				retained += len(source)
				if retained > 64<<20 {
					return false
				}
			}
			dep, err := parseGoModule(dependency["go.mod"])
			if err != nil || dep.name != module {
				return false
			}
			// Replacement directives in dependency modules are ignored by Go.
			for name, required := range dep.require {
				if old, ok := selected[name]; !ok || compareModuleVersion(old, required) < 0 {
					selected[name] = required
				}
			}
			seen[module], all[module] = version, dependency
		}
	}
	return false
}

func goImportsLocal(files map[string]string, main goModule, base string, deps map[string]map[string]string, goroot string, vendor bool) bool {
	sets := []map[string]string{files}
	for _, dependency := range deps {
		sets = append(sets, dependency)
	}
	for _, set := range sets {
		for name, source := range set {
			if !strings.HasSuffix(name, ".go") {
				continue
			}
			for _, imp := range goImportPaths(source) {
				if imp == "C" {
					if os.Getenv("CGO_ENABLED") != "0" {
						return false
					}
					continue
				}
				if os.Getenv("CGO_ENABLED") != "0" && (imp == "net" || imp == "os/user" || imp == "runtime/cgo") {
					return false
				}
				if imp == main.name || strings.HasPrefix(imp, main.name+"/") {
					continue
				}
				if !strings.Contains(strings.Split(imp, "/")[0], ".") {
					if info, err := os.Stat(filepath.Join(goroot, "src", filepath.FromSlash(imp))); err != nil || !info.IsDir() {
						return false
					}
					continue
				}
				if vendor {
					prefix := path.Join(base, "vendor", imp) + "/"
					found := false
					for file := range files {
						if strings.HasPrefix(file, prefix) {
							found = true
							break
						}
					}
					if !found {
						return false
					}
					continue
				}
				found := false
				for module := range deps {
					if imp == module || strings.HasPrefix(imp, module+"/") {
						found = true
						break
					}
				}
				if !found {
					return false
				}
			}
		}
	}
	return true
}
