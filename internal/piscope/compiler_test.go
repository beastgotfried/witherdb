//go:build darwin || linux

package piscope

import (
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCompilerPlans(t *testing.T) {
	for _, tt := range []struct{ action, family string }{
		{"gofmt -l rest/server.go", FamilyGoSyntax}, {"go build ./...", FamilyGo}, {"go test -json ./...", FamilyGo},
		{"python3 -m py_compile src/parser.py", FamilyPythonSyntax}, {"python -m py_compile a.py b.py", FamilyPythonSyntax},
		{"python3 -I -S -B -m py_compile a.py", FamilyPythonSyntax},
		{"tsc --noEmit -p configs/tsconfig.json --pretty false", FamilyTypeScript},
		{"./node_modules/.bin/tsc --noEmit", FamilyTypeScript},
		{"tsc --noEmit --jsx react", FamilyTypeScript},
	} {
		p := Analyze(tt.action)
		if !p.Eligible || p.Family != tt.family {
			t.Errorf("%q: %+v", tt.action, p)
		}
	}
	for _, action := range []string{
		"gofmt -w server.go", "gofmt -l ../server.go", "gofmt -l .", "gofmt -l", "go build -toolexec=helper ./...", "go build -o /tmp/out ./...", "go build -json ./...", "go build example.invalid/mod",
		"python3 -m py_compile ../a.py", "python3 -m py_compile -", "python3 -c print", "python3 -m compileall .",
		"python3 -I -I -m py_compile a.py", "python3 -m py_compile /tmp/a.py", "python3 -m py_compile a.py; true",
		"tsc --noEmit --jsx unsupported", "npx tsc --noEmit", "tsc --build --noEmit", "tsc --watch --noEmit", "tsc --noEmit -p ../config.json", "tsc --noEmit -p . src/a.ts",
	} {
		if p := Analyze(action); p.Eligible {
			t.Errorf("unsafe compiler plan %q: %+v", action, p)
		}
	}
}

func compilerTake(t *testing.T, root, action string) string {
	t.Helper()
	digest, err := ExecutionSnapshot(context.Background(), root, ".", Analyze(action))
	if err != nil || len(digest) != 64 {
		t.Fatalf("compiler snapshot %q: %q, %v", action, digest, err)
	}
	return digest
}

func TestCompilerAllWorktreeChanges(t *testing.T) {
	root := worktree(t)
	put(t, root, "go.mod", "module example.invalid/local\n\ngo 1.23\n")
	put(t, root, "main.go", "package main\nfunc main() { missing() }\n")
	put(t, root, ".gitignore", "ignored.txt\n")
	put(t, root, ".git/HEAD", "synthetic branch\n")
	action := "go build ./..."
	for _, name := range []string{"untracked.go", "ignored.txt", ".hidden/input", "staged.txt", "go.sum", "vendor/data.bin"} {
		before := compilerTake(t, root, action)
		contents := "uncommitted input"
		if strings.HasSuffix(name, ".go") {
			contents = "package main\nconst X = 1\n"
		}
		put(t, root, name, contents)
		added := compilerTake(t, root, action)
		if before == added || added != compilerTake(t, root, action) {
			t.Fatalf("addition/repeat missed: %s", name)
		}
		put(t, root, name, contents+"\n")
		if compilerTake(t, root, action) == added {
			t.Fatalf("modification missed: %s", name)
		}
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
		if compilerTake(t, root, action) == added {
			t.Fatalf("deletion missed: %s", name)
		}
	}
	before := compilerTake(t, root, action)
	put(t, root, ".git/HEAD", "a different commit\n")
	if compilerTake(t, root, action) != before {
		t.Fatal("compiler evidence depends on commit metadata")
	}
}

func TestPythonSyntaxScopeDoesNotRunImports(t *testing.T) {
	root := worktree(t)
	put(t, root, "module.py", "import subprocess\nsubprocess.run(['/not/executed'])\ndef broken(:\n")
	before := compilerTake(t, root, "python3 -m py_compile module.py")
	put(t, root, "module.py", "import subprocess\nsubprocess.run(['/not/executed'])\ndef repaired(): pass\n")
	if compilerTake(t, root, "python3 -m py_compile module.py") == before {
		t.Fatal("repair did not change syntax state")
	}
	put(t, root, "py_compile.py", "raise RuntimeError('shadow')")
	if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("python3 -m py_compile module.py")); err == nil {
		t.Fatal("accepted project compiler shadow")
	}
}

func TestTypeScriptOrdinaryConfigs(t *testing.T) {
	root := worktree(t)
	put(t, root, "tsconfig.json", "// ordinary JSONC\n{\"extends\": \"./config/base.json\", \"include\": [\"src/**/*.tsx\",], \"compilerOptions\": {\"baseUrl\": \".\", \"paths\": {\"@/*\": [\"src/*\"]}},}")
	put(t, root, "config/base.json", `{ "compilerOptions": { "strict": true, "jsx": "react-jsx", "noEmit": true } }`)
	put(t, root, "package.json", `{ "type": "module", "types": "src/index.ts" }`)
	put(t, root, "src/index.tsx", `export const view: number = "wrong";`)
	before := compilerTake(t, root, "tsc --noEmit")
	put(t, root, "src/index.tsx", `export const view: number = 42;`)
	if compilerTake(t, root, "tsc --noEmit") == before {
		t.Fatal("TSX repair omitted")
	}
	for _, config := range []string{
		`{"extends":"../outside.json"}`, `{"compilerOptions":{"typeRoots":["/external"]}}`,
		`{"compilerOptions":{"plugins":[{"name":"arbitrary"}]}}`, `{"include":["../**/*.ts"]}`,
		`{"references":[{"path":"../external"}]}`, `{"compilerOptions":{"paths":{"*": ["../../*"]}}}`,
	} {
		put(t, root, "tsconfig.json", config)
		if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
			t.Errorf("external config accepted: %s", config)
		}
	}
	put(t, root, "tsconfig.json", `{}`)
	put(t, root, "src/index.tsx", `import type { Outside } from "../../outside";`)
	if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
		t.Fatal("external type input accepted")
	}
}

func cleanCompilerEnv(t *testing.T, parent string) {
	t.Helper()
	for _, key := range []string{"GOFLAGS", "GOEXPERIMENT", "GODEBUG", "GOCACHEPROG", "GOTMPDIR", "GOROOT", "BASH_ENV", "ENV", "CDPATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH", "DYLD_FRAMEWORK_PATH", "NODE_OPTIONS", "NODE_PATH", "PYTHONPATH", "PYTHONHOME", "PYTHONPYCACHEPREFIX", "PYTHONSTARTUP", "PYTHONINSPECT", "__PYVENV_LAUNCHER__"} {
		t.Setenv(key, "")
	}
	t.Setenv("GOENV", "off")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("CGO_ENABLED", "0")
	t.Setenv("HOME", parent)
	t.Setenv("GOCACHE", filepath.Join(parent, "cache"))
	t.Setenv("GOMODCACHE", filepath.Join(parent, "modcache"))
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
}

func TestRealGoCompilerFailureRepeatRepair(t *testing.T) {
	parent := worktree(t)
	root := filepath.Join(parent, "project")
	cleanCompilerEnv(t, parent)
	t.Setenv("PATH", filepath.Join(runtime.GOROOT(), "bin")+":/usr/bin:/bin")
	put(t, root, "go.mod", "module example.invalid/local\n\ngo 1.23\n")
	put(t, root, "local.go", "package local\nfunc Value() int { return missing }\n")
	for _, action := range []string{"go build ./...", "go test -json ./..."} {
		started := time.Now()
		env := EnvironmentAt(context.Background(), root, ".", action)
		t.Logf("%s environment %s", action, time.Since(started))
		if len(env) != 64 {
			t.Fatalf("real Go toolchain was not bound: %q", env)
		}
		cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), strings.Fields(action)[1:]...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "undefined: missing") {
			t.Fatalf("compiler diagnostic: %s, %v", out, err)
		}
		if got := EnvironmentAt(context.Background(), root, ".", action); got != env {
			t.Fatalf("unchanged compiler failure lost environment state: %s vs %s", got, env)
		}
	}
	before := compilerTake(t, root, "go build ./...")
	put(t, root, "local.go", "package local\nfunc Value() int { return 42 }\n")
	if compilerTake(t, root, "go build ./...") == before {
		t.Fatal("repair omitted")
	}
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "./...")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("repaired build: %s, %v", out, err)
	}
}

func TestRealPythonSyntaxFailureRepeatRepair(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no Python installed")
	}
	parent := worktree(t)
	root := filepath.Join(parent, "project")
	cleanCompilerEnv(t, parent)
	venv := filepath.Join(parent, "venv")
	cmd := exec.Command(python, "-I", "-B", "-m", "venv", "--without-pip", venv)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("no usable temporary venv: %s (%v)", out, err)
	}
	t.Setenv("PATH", filepath.Join(venv, "bin")+":/usr/bin:/bin")
	put(t, root, "module.py", "def broken(:\n    pass\n")
	action := "python3 -I -S -B -m py_compile module.py"
	started := time.Now()
	env := EnvironmentAt(context.Background(), root, ".", action)
	t.Logf("Python environment %s", time.Since(started))
	if len(env) != 64 {
		t.Fatal("real Python toolchain was not bound")
	}
	cmd = exec.Command(filepath.Join(venv, "bin", "python3"), "-I", "-S", "-B", "-m", "py_compile", "module.py")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "SyntaxError") {
		t.Fatalf("syntax diagnostic: %s, %v", out, err)
	}
	if got := EnvironmentAt(context.Background(), root, ".", action); got != env {
		t.Fatalf("unchanged syntax state: %s vs %s", got, env)
	}
	put(t, root, "module.py", "def repaired():\n    return 42\n")
	if got := EnvironmentAt(context.Background(), root, ".", action); got == "" || got == env {
		t.Fatalf("repair state: %s", got)
	}
	cmd = exec.Command(filepath.Join(venv, "bin", "python3"), "-I", "-S", "-B", "-m", "py_compile", "module.py")
	cmd.Dir = root
	repaired := EnvironmentAt(context.Background(), root, ".", action)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("repaired syntax: %s, %v", out, err)
	}
	if after := EnvironmentAt(context.Background(), root, ".", action); after == "" || after != repaired {
		t.Fatal("generated bytecode changed isolated py_compile input")
	}
	put(t, root, "__pycache__/other.py", "x=42")
	if after := EnvironmentAt(context.Background(), root, ".", action); after == repaired {
		t.Fatal("unrelated source in bytecode directory omitted")
	}
}

func TestRealTypeScriptFailureRepeatRepair(t *testing.T) {
	compiler := os.Getenv("PISCOPE_TEST_TYPESCRIPT")
	if compiler == "" {
		t.Skip("set PISCOPE_TEST_TYPESCRIPT to an isolated installed TypeScript package")
	}
	node, err := exec.LookPath("node")
	if value := os.Getenv("PISCOPE_TEST_NODE"); value != "" {
		node = value
		err = nil
	}
	if err != nil {
		t.Skip("no Node installed")
	}
	parent := worktree(t)
	root := filepath.Join(parent, "project")
	cleanCompilerEnv(t, parent)
	copyFixtureTree(t, compiler, filepath.Join(root, "node_modules/typescript"))
	bin := filepath.Join(root, "node_modules/.bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../typescript/bin/tsc", filepath.Join(bin, "tsc")); err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(parent, "tools")
	if err := os.Mkdir(tools, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(node, filepath.Join(tools, "node")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+tools+":/usr/bin:/bin")
	put(t, root, "tsconfig.json", "// real JSONC\n{\"compilerOptions\":{\"strict\":true,\"jsx\":\"preserve\"},\"include\":[\"src/**/*.tsx\",],}")
	put(t, root, "src/view.tsx", `export const view: number = "wrong";`)
	for _, action := range []string{"tsc --noEmit", "./node_modules/.bin/tsc --noEmit"} {
		if _, _, err := compilerSnapshot(context.Background(), root, ".", Analyze(action)); err != nil {
			t.Fatalf("local TS state: %v", err)
		}
		started := time.Now()
		env := EnvironmentAt(context.Background(), root, ".", action)
		t.Logf("%s environment %s", action, time.Since(started))
		if len(env) != 64 {
			t.Fatalf("real TypeScript toolchain not bound: %q", env)
		}
		cmd := exec.Command(filepath.Join(bin, "tsc"), "--noEmit")
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "TS2322") {
			t.Fatalf("type diagnostic: %s, %v", out, err)
		}
		if got := EnvironmentAt(context.Background(), root, ".", action); got != env {
			t.Fatalf("unchanged type state: %s vs %s", got, env)
		}
	}
	put(t, root, "src/view.tsx", `export const view: number = 42;`)
	cmd := exec.Command(filepath.Join(bin, "tsc"), "--noEmit")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("repaired typecheck: %s, %v", out, err)
	}
}

func copyFixtureTree(t *testing.T, source, target string) {
	t.Helper()
	if err := filepath.WalkDir(source, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, name)
		if err != nil {
			return err
		}
		out := filepath.Join(target, rel)
		if entry.IsDir() {
			return os.MkdirAll(out, 0700)
		}
		if entry.Type() != 0 {
			return ErrUnknown
		}
		in, err := os.Open(name)
		if err != nil {
			return err
		}
		defer in.Close()
		f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY, 0700)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(f, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
