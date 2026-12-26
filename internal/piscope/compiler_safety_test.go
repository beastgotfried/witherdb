//go:build darwin || linux

package piscope

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func fakeGoEnvironment(t *testing.T) (string, string, string) {
	t.Helper()
	parent := worktree(t)
	root, tool := filepath.Join(parent, "project"), filepath.Join(parent, "toolchain")
	cleanCompilerEnv(t, parent)
	for _, key := range []string{"GO111MODULE", "GOFIPS140"} {
		t.Setenv(key, "")
	}
	put(t, tool, "bin/go", "\x7fELFsynthetic tool bytes; never executed")
	if err := os.Chmod(filepath.Join(tool, "bin/go"), 0700); err != nil {
		t.Fatal(err)
	}
	put(t, tool, "VERSION", "go1.23.2\n")
	put(t, tool, "src/fmt/print.go", "package fmt\n")
	t.Setenv("PATH", filepath.Join(tool, "bin")+":/usr/bin:/bin")
	put(t, root, "go.mod", "module example.invalid/local\n\ngo 1.23\n")
	put(t, root, "local.go", "package local\nfunc Value() int { return missing }\n")
	return root, tool, parent
}

func TestCompilerEnvironmentInvalidationAndFailOpen(t *testing.T) {
	root, tool, parent := fakeGoEnvironment(t)
	take := func() string { return EnvironmentAt(context.Background(), root, ".", "go build ./...") }
	before := take()
	if len(before) != 64 || take() != before {
		t.Fatal("fixture did not establish stable environment")
	}
	t.Setenv("SYNTHETIC_COMPILER_MODE", "changed")
	changed := take()
	if changed == before || changed == "" {
		t.Fatal("environment change omitted")
	}
	put(t, tool, "src/fmt/print.go", "package fmt\n// changed\n")
	if got := take(); got == changed || got == "" {
		t.Fatal("toolchain source change omitted")
	}
	for _, key := range []string{"GOFLAGS", "BASH_ENV", "GOCACHEPROG", "GOEXPERIMENT", "GODEBUG", "GO111MODULE", "GOFIPS140"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "unknown")
			if take() != "" {
				t.Fatal("unknown environment produced evidence")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if EnvironmentAt(ctx, root, ".", "go build ./...") != "" {
		t.Fatal("cancellation produced evidence")
	}
	for _, action := range []string{"make build", "go build ./... && true", "curl example.invalid", "sleep 1"} {
		if EnvironmentAt(context.Background(), root, ".", action) != "" {
			t.Fatalf("arbitrary action produced evidence: %q", action)
		}
	}
	put(t, tool, "bin/go", "#!/bin/sh\ntouch "+filepath.Join(parent, "must-not-run")+"\n")
	if take() != "" {
		t.Fatal("script wrapper produced compiler evidence")
	}
	if !absent(filepath.Join(parent, "must-not-run")) {
		t.Fatal("discovery executed a wrapper")
	}
}

func TestGoDependencyBinding(t *testing.T) {
	root, _, parent := fakeGoEnvironment(t)
	put(t, root, "go.mod", "module example.invalid/local\n\ngo 1.23\nrequire example.invalid/dep v1.0.0\n")
	put(t, root, "local.go", "package local\nimport \"example.invalid/dep\"\nfunc Value() int { return dep.Value }\n")
	cache := filepath.Join(parent, "modcache")
	put(t, cache, "example.invalid/dep@v1.0.0/go.mod", "module example.invalid/dep\n\ngo 1.23\n")
	put(t, cache, "example.invalid/dep@v1.0.0/value.go", "package dep\nconst Value = 41\n")
	put(t, cache, "cache/download/example.invalid/dep/@v/v1.0.0.mod", "module example.invalid/dep\n\ngo 1.23\n")
	put(t, cache, "cache/download/example.invalid/dep/@v/v1.0.0.ziphash", "h1:synthetic fixture hash; no command is executed\n")
	take := func() string { return EnvironmentAt(context.Background(), root, ".", "go build ./...") }
	before := take()
	if before == "" {
		t.Fatal("complete module cache not bound")
	}
	put(t, cache, "example.invalid/dep@v1.0.0/value.go", "package dep\nconst Value = 42\n")
	if got := take(); got == "" || got == before {
		t.Fatal("external dependency source change omitted")
	}
	if err := os.Remove(filepath.Join(cache, "cache/download/example.invalid/dep/@v/v1.0.0.ziphash")); err != nil {
		t.Fatal(err)
	}
	if take() != "" {
		t.Fatal("incomplete cached module produced evidence")
	}
	put(t, root, "go.mod", "module example.invalid/local\n\ngo 1.23\nrequire example.invalid/dep v1.0.0\nreplace example.invalid/dep => ./deps/dep\n")
	put(t, root, "deps/dep/go.mod", "module example.invalid/dep\n\ngo 1.23\n")
	put(t, root, "deps/dep/value.go", "package dep\nconst Value = 42\n")
	if take() == "" {
		t.Fatal("local replacement not bound")
	}
	put(t, root, "go.mod", "module example.invalid/local\n\ngo 1.23\nrequire example.invalid/dep v1.0.0\n")
	put(t, root, "vendor/modules.txt", "# example.invalid/dep v1.0.0\n## explicit; go 1.23\nexample.invalid/dep\n")
	put(t, root, "vendor/example.invalid/dep/value.go", "package dep\nconst Value = 42\n")
	if take() == "" {
		t.Fatal("vendored inputs not bound")
	}
}

func TestPlainGoTestNeedsNoRuntimeSources(t *testing.T) {
	root, _, _ := fakeGoEnvironment(t)
	if p := Analyze("go test -json ./..."); !p.GoTest || !p.JSON {
		t.Fatalf("JSON test mode missing: %+v", p)
	}
	if p := Analyze("go build ./..."); p.GoTest || p.JSON {
		t.Fatalf("build mode wrong: %+v", p)
	}
	compilerTake(t, root, "go test ./...")
	put(t, root, "local_test.go", "package local\nimport \"testing\"\nfunc TestValue(t *testing.T) {}\n")
	if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("go test ./...")); err == nil {
		t.Fatal("plain test runtime source accepted")
	}
	compilerTake(t, root, "go test -json ./...")
}

func TestUnterminatedConfigCommentFailsOpen(t *testing.T) {
	for _, s := range []string{"/*", "{}/*", "/*unfinished"} {
		if _, ok := jsonc(s); ok {
			t.Fatalf("accepted malformed JSONC %q", s)
		}
	}
}

func TestTypeScriptExternalPragmasAndDeclarations(t *testing.T) {
	root := worktree(t)
	put(t, root, "tsconfig.json", "{}")
	for _, source := range []string{
		`/// <reference preserve="true" path="../outside.d.ts" />`,
		`/// <reference types="node" path="../outside.d.ts" />`,
		`/** @jsxImportSource ../outside */`,
	} {
		put(t, root, "main.tsx", source+"\nconst value: number = outside;\n")
		if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
			t.Errorf("accepted external pragma %s", source)
		}
	}
	put(t, root, "main.tsx", `import {value} from "./lib/src/index"; const n: number=value;`)
	put(t, root, "tsconfig.json", `{"files":["main.tsx"],"references":[{"path":"./lib"}]}`)
	put(t, root, "lib/tsconfig.json", `{"compilerOptions":{"composite":true,"rootDir":"src","declarationDir":"../../external"},"files":["src/index.ts"]}`)
	put(t, root, "lib/src/index.ts", "export const value = 1;")
	if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
		t.Error("accepted external declarationDir")
	}
}

func TestTypeScriptCommentTerminators(t *testing.T) {
	root := worktree(t)
	put(t, root, "tsconfig.json", "{}")
	for _, term := range []string{"\n", "\r", "\r\n", "\u2028", "\u2029"} {
		put(t, root, "main.ts", "import { value } from//comment"+term+"\"../outside\";\nconst n: number=value;\n")
		if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
			t.Errorf("accepted external import after %q", term)
		}
		put(t, root, "main.ts", "export const x=1;")
		put(t, root, "tsconfig.json", "{//comment"+term+"\"include\":[\"../external.ts\"]\n}")
		if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
			t.Errorf("accepted external config after %q", term)
		}
		put(t, root, "tsconfig.json", "{}")
	}
}

func TestTypeScriptExternalResolutionSpellings(t *testing.T) {
	root := worktree(t)
	put(t, root, "tsconfig.json", `{}`)
	for _, source := range []string{
		`import type { X } from /* comment */ "../outside";`,
		"import type { X } from\u00a0'../outside';",
		"const x = import(/* comment */ `../outside`);",
		"// import(`ignored\nconst x = import(`../outside`);\n// `",
		"import type { X } from '../out\\\nside';",
		`import type { X } from "pkg/../../../outside";`,
		`import type { X } from "./child'/../../outside";`,
		"\xff\xfei\x00m\x00p\x00o\x00r\x00t\x00",
	} {
		put(t, root, "input.mts", source)
		if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
			t.Errorf("external source accepted: %q", source)
		}
	}
	put(t, root, "input.mts", "export const value = 42;\n")
	for _, config := range []string{
		`{"compilerOptions":{"types":["../outside"]}}`,
		`{"compilerOptions":{"jsxImportSource":"../outside"}}`,
		`{"compilerOptions":{"moduleSuffixes":["/../../../outside"]}}`,
		`{"compilerOptions":{"allowJs":true}}`,
	} {
		put(t, root, "tsconfig.json", config)
		if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
			t.Errorf("external compiler option accepted: %s", config)
		}
	}
}

func TestTypeScriptLocalExecutableLinks(t *testing.T) {
	root := worktree(t)
	put(t, root, "tsconfig.json", `{}`)
	put(t, root, "input.ts", "export const value = 42;\n")
	put(t, root, "node_modules/compiler/bin/tsc", "synthetic executable bytes\n")
	bin := filepath.Join(root, "node_modules/.bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "tsc")
	if err := os.Symlink("../compiler/bin/tsc", link); err != nil {
		t.Fatal(err)
	}
	before := compilerTake(t, root, "tsc --noEmit")
	put(t, root, "node_modules/compiler/bin/tsc", "changed executable bytes\n")
	if compilerTake(t, root, "tsc --noEmit") == before {
		t.Fatal("executable link target omitted")
	}
	if _, err := Snapshot(context.Background(), root, "."); err == nil {
		t.Fatal("general snapshot symlink policy weakened")
	}
	for _, target := range []string{"../../../outside", "../compiler", "../missing"} {
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
			t.Fatalf("unsafe executable link accepted: %q", target)
		}
	}
}

func TestTypeScriptDocumentationLink(t *testing.T) {
	root := worktree(t)
	put(t, root, "tsconfig.json", "{}")
	put(t, root, "docs/help.md", "v1")
	link := filepath.Join(root, "README.md")
	if err := os.Symlink("docs/help.md", link); err != nil {
		t.Fatal(err)
	}
	before := compilerTake(t, root, "tsc --noEmit")
	put(t, root, "docs/help.md", "v2")
	if before == compilerTake(t, root, "tsc --noEmit") {
		t.Fatal("local link target omitted")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../other.md", link); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("tsc --noEmit")); err == nil {
		t.Fatal("external link accepted")
	}
}

func TestCompilerConcurrentReadersAndBudget(t *testing.T) {
	root, _, _ := fakeGoEnvironment(t)
	put(t, root, "data.bin", strings.Repeat("a", 64<<10))
	want := compilerTake(t, root, "go build ./...")
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := ExecutionSnapshot(context.Background(), root, ".", Analyze("go build ./..."))
			if err != nil || got != want {
				t.Errorf("concurrent reader: %q, %v", got, err)
			}
		}()
	}
	wg.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	if got, err := ExecutionSnapshot(ctx, root, ".", Analyze("go build ./...")); got != "" || err == nil {
		t.Fatal("deadline produced partial evidence")
	}
}
