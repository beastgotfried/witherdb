package piscope

import (
	"context"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Compiler evidence is deliberately distinct from execution evidence: these
// plans authorize only compiler diagnostics, never the outcome of running tests,
// generated code, scripts, plugins, network requests or a linker.
var compilerLimits = limits{entries: 32768, depth: 48, file: 32 << 20, total: 128 << 20, duration: 1000 * time.Millisecond}

func compilerFile(name string) bool {
	base := path.Base(name)
	return base == "go.mod" || base == "go.work" || base == "modules.txt" || base == "package.json" ||
		strings.HasSuffix(base, ".json") || strings.HasSuffix(base, ".jsonc") ||
		strings.HasSuffix(base, ".go") || strings.HasSuffix(base, ".s") || strings.HasSuffix(base, ".S") ||
		strings.HasSuffix(base, ".h") || strings.HasSuffix(base, ".py") || strings.HasSuffix(base, ".pyc") || strings.HasSuffix(base, ".so") ||
		typeScriptSource(base) ||
		strings.HasSuffix(base, ".js") || strings.HasSuffix(base, ".jsx")
}

func compilerSnapshot(ctx context.Context, root, dir string, plan Plan) (string, map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, compilerLimits.duration)
	defer cancel()
	if !plan.Eligible || len(plan.argv) == 0 {
		return "", nil, ErrUnknown
	}
	checked := Analyze(strings.Join(plan.argv, " "))
	if !checked.Eligible || checked.Canonical != plan.Canonical || checked.Family != plan.Family || checked.GoTest != plan.GoTest || checked.JSON != plan.JSON {
		return "", nil, ErrUnknown
	}
	files := make(map[string]string)
	var linkPolicy func(string) bool
	if plan.Family == FamilyTypeScript {
		// A tool link or documentation link can remain inside the worktree.
		// Never follow directory links or arbitrary source redirects.
		linkPolicy = func(name string) bool {
			return strings.HasSuffix("/"+path.Dir(name), "/node_modules/.bin") || strings.EqualFold(path.Ext(name), ".md")
		}
	}
	budget := compilerLimits
	if plan.Family == FamilyPythonSyntax && slices.Contains(plan.argv, "-I") && slices.Contains(plan.argv, "-S") {
		targets := pythonModuleArgs(plan.argv[1:])[2:]
		if len(targets) == 1 {
			target := path.Join(filepath.ToSlash(dir), targets[0])
			budget.bytecodeDir = path.Join(path.Dir(target), "__pycache__")
			budget.bytecodeStem = strings.TrimSuffix(path.Base(target), ".py")
		}
	}
	digest, err := captureSelected(ctx, root, dir, budget, files, compilerFile, nil, linkPolicy)
	if err != nil {
		return "", nil, err
	}
	switch plan.Family {
	case FamilyGoSyntax:
		if _, ok := files[path.Join(filepath.ToSlash(dir), plan.argv[2])]; !ok {
			return "", nil, ErrUnknown
		}
	case FamilyGo:
		if plan.GoTest && !plan.JSON {
			// With no local test files, go test cannot execute a test binary.
			// Otherwise compiler-looking runtime output is not provenance.
			for name := range files {
				if strings.HasSuffix(name, "_test.go") {
					return "", nil, ErrUnknown
				}
			}
		}
		_, _, err = goProject(files, dir)
		if err == nil {
			err = goSources(ctx, files)
		}
	case FamilyPythonSyntax:
		for _, target := range pythonModuleArgs(plan.argv[1:])[2:] {
			if _, ok := files[path.Join(filepath.ToSlash(dir), target)]; !ok {
				err = ErrUnknown
			}
		}
		shadow := path.Join(filepath.ToSlash(dir), "py_compile")
		for name := range files {
			if name == shadow+".py" || strings.HasPrefix(name, shadow+"/") {
				err = ErrUnknown
			}
		}
	case FamilyTypeScript:
		err = typeScriptProject(ctx, root, dir, files, plan)
	default:
		err = ErrUnknown
	}
	if err != nil {
		return "", nil, err
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	return digest, files, nil
}

func nearest(files map[string]string, dir, base string) (string, bool) {
	dir = filepath.ToSlash(filepath.Clean(dir))
	for {
		name := path.Join(dir, base)
		if _, ok := files[name]; ok {
			return name, true
		}
		if dir == "." {
			return "", false
		}
		dir = path.Dir(dir)
	}
}

var assemblyInclude = regexp.MustCompile(`^\s*#\s*include\s+["<]([^">]+)[">]\s*(?://.*)?$`)

func goSources(ctx context.Context, files map[string]string) error {
	for name, source := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.HasSuffix(name, ".go") {
			// Parse imports even when the file contains the compiler failure.
			f, err := parser.ParseFile(token.NewFileSet(), "input.go", source, parser.ImportsOnly)
			if f != nil {
				for _, imp := range f.Imports {
					value, e := strconv.Unquote(imp.Path.Value)
					if e != nil || strings.HasPrefix(value, "/") || strings.Contains(value, "..") {
						return ErrUnknown
					}
				}
			}
			// Syntax errors can prevent parsing the imports; no attempt is made
			// to infer dependency completeness from an incomplete syntax tree.
			if err != nil {
				return ErrUnknown
			}
			for _, line := range strings.Split(source, "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "//go:cgo_") || strings.HasPrefix(line, "//go:embed") && strings.Contains(strings.ToLower(line), ".git") {
					return ErrUnknown
				}
			}
		}
		if strings.HasSuffix(name, ".s") || strings.HasSuffix(name, ".S") || strings.HasSuffix(name, ".h") {
			for _, line := range strings.Split(source, "\n") {
				if !strings.Contains(line, "include") || !strings.HasPrefix(strings.TrimSpace(line), "#") {
					continue
				}
				m := assemblyInclude.FindStringSubmatch(line)
				if m == nil {
					return ErrUnknown
				}
				if m[1] == "textflag.h" || m[1] == "funcdata.h" || m[1] == "asm_amd64.h" || m[1] == "asm_ppc64x.h" {
					continue
				}
				if !localReference(name, m[1]) {
					return ErrUnknown
				}
			}
		}
	}
	return nil
}

func goImportPaths(source string) []string {
	f, _ := parser.ParseFile(token.NewFileSet(), "input.go", source, parser.ImportsOnly)
	var result []string
	if f != nil {
		for _, imp := range f.Imports {
			if value, err := strconv.Unquote(imp.Path.Value); err == nil {
				result = append(result, value)
			}
		}
	}
	return result
}

func localReference(from, value string) bool {
	return value != "" && !strings.ContainsAny(value, "\\\x00\r\n:") && !path.IsAbs(value) &&
		filepath.IsLocal(path.Join(path.Dir(from), value)) &&
		!strings.Contains("/"+path.Join(path.Dir(from), value)+"/", "/.git/")
}
