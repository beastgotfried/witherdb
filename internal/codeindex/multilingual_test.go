package codeindex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func pythonParsers(t *testing.T) *parsers {
	t.Helper()
	p := newParsers()
	if p.python == "" {
		t.Skip("isolated Python parser unavailable; set WITHERDB_CODEINDEX_PYTHON to a trusted absolute interpreter path")
	}
	return p
}

func typescriptParsers(t *testing.T) *parsers {
	t.Helper()
	p := newParsers()
	if p.tsID == "unavailable" {
		t.Skip("set WITHERDB_CODEINDEX_NODE and WITHERDB_CODEINDEX_TYPESCRIPT to trusted absolute tool paths")
	}
	return p
}

func declaration(t *testing.T, f facts, name string) Declaration {
	t.Helper()
	for _, d := range f.Declarations {
		if d.Name == name {
			return d
		}
	}
	t.Fatalf("missing %s in %+v", name, f)
	return Declaration{}
}

func TestPythonASTPositionsPackagesAndExports(t *testing.T) {
	p := pythonParsers(t)
	src := "__all__ = ['Box', 'public']\nfrom . import sibling\nfrom ..core import Item\nimport pkg.deep\n@decorate\nclass Box:\n    def méthode(self):\n        def inner():\n            return '😀'\n        return inner()\nasync def public(x: int) -> int:\n    return x\n_private = 1\n"
	f := p.extractOne("pkg/main.py", []byte(src))
	if f.Partial || len(f.Dependencies) != 3 || !reflect.DeepEqual(f.Exports, []string{"Box", "public"}) {
		t.Fatalf("facts = %+v", f)
	}
	box := declaration(t, f, "Box")
	if box.Kind != "class" || !box.Exported || box.Start.Line != 5 || src[box.Start.Offset:box.End.Offset] != "@decorate\nclass Box:\n    def méthode(self):\n        def inner():\n            return '😀'\n        return inner()" {
		t.Fatalf("class = %+v", box)
	}
	method := declaration(t, f, "Box.méthode")
	if method.Kind != "method" || method.Start.Column != 5 || method.End.Column != 23 {
		t.Fatalf("method = %+v", method)
	}
	inner := declaration(t, f, "Box.méthode.inner")
	if src[inner.Start.Offset:inner.End.Offset] != "def inner():\n            return '😀'" {
		t.Fatalf("nested range = %q", src[inner.Start.Offset:inner.End.Offset])
	}
	if declaration(t, f, "_private").Exported {
		t.Fatal("private exported")
	}
	stub := p.extractOne("types.pyi", []byte("class Protocol:\n    def ping(self) -> None: ...\n"))
	if stub.Partial || declaration(t, stub, "Protocol.ping").Kind != "method" {
		t.Fatal(stub)
	}
	if !p.extractOne("broken.py", []byte("def broken(:\n")).Partial {
		t.Fatal("syntax error reported complete")
	}
}

func TestTypeScriptASTTSXDeclarationsAndBytePositions(t *testing.T) {
	p := typescriptParsers(t)
	src := "import type { Option } from './types.js';\nexport { Thing as Renamed } from './dep';\nexport default class View {\n  render(): string { const emoji = '😀'; return 'é'; }\n}\nexport const Component = () => <div>é😀</div>;\nexport interface Shape { size: number; run(): void; }\n"
	f := p.extractOne("view.tsx", []byte(src))
	if f.Partial || !reflect.DeepEqual(f.Imports, []string{"./dep", "./types.js"}) {
		t.Fatalf("facts = %+v", f)
	}
	method := declaration(t, f, "View.render")
	if method.Kind != "method" || src[method.Start.Offset:method.End.Offset] != "render(): string { const emoji = '😀'; return 'é'; }" || method.End.Column != 58 {
		t.Fatalf("method = %+v", method)
	}
	if declaration(t, f, "Component").Kind != "func" || declaration(t, f, "Shape.run").Kind != "method" {
		t.Fatal(f)
	}
	stub := p.extractOne("types.d.ts", []byte("export declare function call(value: string): void;\ndeclare class Service { get value(): string; work(): void; }\n"))
	if stub.Partial || declaration(t, stub, "call").Start.Column != 1 || declaration(t, stub, "Service.work").Kind != "method" {
		t.Fatal(stub)
	}
	if p.version("same.ts") == p.version("same.tsx") {
		t.Fatal("TS and TSX parser dialects share a cache identity")
	}
	if !p.extractOne("broken.ts", []byte("export class { broken( ")).Partial {
		t.Fatal("syntax error reported complete")
	}
}

func TestParsersIsolationPrivacyAndUnavailable(t *testing.T) {
	root := t.TempDir()
	sentinel := filepath.Join(root, "executed")
	write(t, root, "sitecustomize.py", "open("+fmt.Sprintf("%q", sentinel)+", 'w').write('unsafe')\n")
	write(t, root, "preload.cjs", "require('node:fs').writeFileSync("+fmt.Sprintf("%q", sentinel)+", 'unsafe');")
	t.Setenv("PYTHONPATH", root)
	t.Setenv("NODE_OPTIONS", "--require="+filepath.Join(root, "preload.cjs"))
	p := pythonParsers(t)
	f := p.extractOne("x.py", []byte("import user@example.net\n"))
	if !f.Partial {
		t.Fatal(f)
	}
	f = p.extractOne("x.py", []byte("from package import user\n# no imports execute\nraise RuntimeError('must never execute')\ndef safe(): pass\n"))
	if f.Partial || declaration(t, f, "safe").Name != "safe" {
		t.Fatal(f)
	}
	if p.tsID != "unavailable" {
		f = p.extractOne("x.ts", []byte("import x from 'user@example.net/private';\nthrow new Error('must never execute');\nexport function safe() {}\n"))
		if !f.Partial || len(f.Imports) != 0 || declaration(t, f, "safe").Name != "safe" {
			t.Fatal(f)
		}
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatal("helper loaded ambient startup code")
	}
	t.Setenv("WITHERDB_CODEINDEX_PYTHON", "relative/python")
	t.Setenv("WITHERDB_CODEINDEX_NODE", "relative/node")
	missing := newParsers()
	if !missing.extractOne("x.py", []byte("def f(): pass")).Partial || !missing.extractOne("x.ts", []byte("export const f = 1;")).Partial {
		t.Fatal("missing tool reported complete")
	}
	if p.version("x.py") == missing.version("x.py") {
		t.Fatal("tool availability did not change parser identity")
	}
	write(t, root, "python", "untrusted repo tool")
	t.Setenv("WITHERDB_CODEINDEX_PYTHON", filepath.Join(root, "python"))
	if newParsers(root).python != "" {
		t.Fatal("accepted repository parser executable")
	}
}

func TestParserBatchesAtRepositoryScale(t *testing.T) {
	if testing.Short() {
		t.Skip("repository-scale parser batches")
	}
	p := pythonParsers(t)
	sources := map[string]source{}
	for i := 0; i < 1001; i++ {
		name, text := fmt.Sprintf("pkg/file%d.py", i), fmt.Sprintf("def function%d(value):\n    return value\n", i)
		data := []byte(text)
		sources[name] = source{hash: digest(data), data: data}
	}
	if p.tsID != "unavailable" {
		for i := 0; i < 2057; i++ {
			data := []byte(fmt.Sprintf("export const Component%d = () => <div>%d</div>;\n", i, i))
			sources[fmt.Sprintf("src/file%d.tsx", i)] = source{hash: digest(data), data: data}
		}
	}
	start := time.Now()
	parsed := p.batch(context.Background(), sources)
	if len(parsed) != len(sources) {
		t.Fatalf("parsed %d of %d", len(parsed), len(sources))
	}
	for key, f := range parsed {
		if f.Partial || len(f.Declarations) != 1 {
			t.Fatalf("%s: %+v", key, f)
		}
	}
	t.Logf("parsed %d synthetic sources in %s, batches <=%d files", len(sources), time.Since(start), maxParserBatchFiles)
}

func multilingualFixture(t *testing.T) string {
	t.Helper()
	root := repositoryFixture(t)
	write(t, root, "pkg/__init__.py", "")
	write(t, root, "pkg/core.py", "class Thing:\n    pass\n")
	write(t, root, "pkg/helpers.pyi", "def help() -> int: ...\n")
	write(t, root, "pkg/main.py", "from .core import Thing\nfrom . import helpers\nclass Runner:\n    def run(self):\n        return Thing()\n")
	write(t, root, "src/dep/index.ts", "export class Controller {}\n")
	write(t, root, "src/types.d.ts", "export interface Options { label: string; }\n")
	write(t, root, "src/view.tsx", "import { Controller } from './dep';\nimport type { Options } from './types';\nexport class View {\n    render(): string { return 'é😀'; }\n}\n")
	write(t, root, "tests/view.test.ts", "import { View } from '../src/view';\ntest('render', () => { new View().render(); });\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "multilingual fixture")
	return root
}

func TestSyncResolveMultilingualAndDependencyFreshness(t *testing.T) {
	pythonParsers(t)
	typescriptParsers(t)
	db := database(t)
	root := multilingualFixture(t)
	first := syncIndex(t, db, "p", root)
	if first.Parsed != 11 || first.ParseErrors != 0 {
		t.Fatalf("report = %+v", first)
	}
	for _, tc := range []struct {
		name   string
		line   int
		symbol string
		files  []string
	}{
		{"pkg/main.py", 5, "pkg/main.py:Runner.run", []string{"pkg/__init__.py", "pkg/core.py", "pkg/helpers.pyi", "pkg/main.py"}},
		{"src/view.tsx", 4, "src/view.tsx:View.render", []string{"src/dep/index.ts", "src/types.d.ts", "src/view.tsx"}},
		{"src/types.d.ts", 1, "src/types.d.ts:Options", []string{"src/types.d.ts"}},
	} {
		scope := resolve(t, db, "p", root, tc.name, tc.line, 10)
		if scope.Partial || !reflect.DeepEqual(scope.Files, tc.files) || !reflect.DeepEqual(scope.Symbols, []string{tc.symbol}) {
			t.Fatalf("%s scope = %+v", tc.name, scope)
		}
	}
	jest := resolve(t, db, "p", root, "tests/view.test.ts", 2, 1)
	if jest.Partial || !reflect.DeepEqual(jest.Files, []string{"src/view.tsx", "tests/view.test.ts"}) {
		t.Fatal(jest)
	}
	if again := syncIndex(t, db, "p", root); again.Parsed != 0 || again.Facts != 0 || again.Updated != 0 {
		t.Fatalf("unchanged = %+v", again)
	}
	for _, tc := range []struct {
		target, dependency string
		line               int
	}{{"pkg/main.py", "pkg/core.py", 5}, {"src/view.tsx", "src/dep/index.ts", 4}} {
		write(t, root, tc.dependency, "// changed dependency\n")
		scope := resolve(t, db, "p", root, tc.target, tc.line, 10)
		if !scope.Partial || len(scope.Symbols) != 1 {
			t.Fatalf("stale import = %+v", scope)
		}
	}
	// An unindexed higher-precedence module must not leave the old index scope.
	write(t, root, "src/dep.ts", "export const replacement = 1;\n")
	scope := resolve(t, db, "p", root, "src/view.tsx", 4, 10)
	if !scope.Partial || strings.Contains(strings.Join(scope.Files, ","), "src/dep/index.ts") {
		t.Fatalf("shadowing candidate = %+v", scope)
	}
}

func TestMultilingualCacheUpgradeDedupAndWorktrees(t *testing.T) {
	pythonParsers(t)
	typescriptParsers(t)
	db := database(t)
	root := multilingualFixture(t)
	write(t, root, "copy.py", "class Thing:\n    pass\n")
	write(t, root, "dialect.ts", "const value = <number>input;\n")
	write(t, root, "dialect.tsx", "const value = <number>input;\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "dedup fixture")
	syncIndex(t, db, "p", root)
	if n := count(t, db, `SELECT count(DISTINCT fact_id) FROM code_files WHERE path IN ('copy.py','pkg/core.py')`); n != 1 {
		t.Fatalf("Python dedup: %d", n)
	}
	if n := count(t, db, `SELECT count(DISTINCT fact_id) FROM code_files WHERE path IN ('dialect.ts','dialect.tsx')`); n != 2 {
		t.Fatalf("dialect separation: %d", n)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, root, "worktree", "add", "--detach", linked, "HEAD")
	t.Cleanup(func() { runGit(t, root, "worktree", "remove", "--force", linked) })
	if report := syncIndex(t, db, "p", linked); report.Parsed != 0 || report.Facts != 0 {
		t.Fatalf("shared = %+v", report)
	}
	write(t, linked, "pkg/main.py", "def changed():\n    return 1\n")
	if scope := resolve(t, db, "p", linked, "pkg/main.py", 2, 5); !scope.Partial || len(scope.Symbols) != 0 {
		t.Fatal(scope)
	}
	syncIndex(t, db, "p", linked)
	if scope := resolve(t, db, "p", linked, "pkg/main.py", 2, 5); scope.Partial || !reflect.DeepEqual(scope.Symbols, []string{"pkg/main.py:changed"}) {
		t.Fatal(scope)
	}
	if scope := resolve(t, db, "p", root, "pkg/main.py", 5, 10); scope.Partial || !reflect.DeepEqual(scope.Symbols, []string{"pkg/main.py:Runner.run"}) {
		t.Fatal(scope)
	}
	if _, err := db.Exec(`UPDATE code_facts SET parser_version='old-parser:'||parser_version,language='text' WHERE language IN ('python','typescript')`); err != nil {
		t.Fatal(err)
	}
	report := syncIndex(t, db, "p", root)
	if report.Parsed != 10 || report.Overlays != 0 {
		t.Fatalf("parser and language upgrade = %+v", report)
	}
	if scope := resolve(t, db, "p", root, "src/view.tsx", 4, 10); scope.Partial {
		t.Fatal(scope)
	}
}

func TestTypeScriptParserAvailabilityInvalidatesCache(t *testing.T) {
	available := typescriptParsers(t)
	db := database(t)
	root := t.TempDir()
	write(t, root, "main.ts", "export function run(): void {}\n")
	t.Setenv("WITHERDB_CODEINDEX_NODE", "")
	first := syncIndex(t, db, "p", root)
	if !first.Partial || first.ParseErrors != 1 {
		t.Fatal(first)
	}
	if scope := resolve(t, db, "p", root, "main.ts", 1, 10); !scope.Partial || len(scope.Symbols) != 0 {
		t.Fatal(scope)
	}
	t.Setenv("WITHERDB_CODEINDEX_NODE", available.node)
	report := syncIndex(t, db, "p", root)
	if report.Parsed != 1 || report.Partial {
		t.Fatal(report)
	}
	if scope := resolve(t, db, "p", root, "main.ts", 1, 10); scope.Partial || !reflect.DeepEqual(scope.Symbols, []string{"main.ts:run"}) {
		t.Fatal(scope)
	}
}

func TestMultilingualLineEndings(t *testing.T) {
	for _, lang := range []string{"python", "typescript"} {
		data := []byte("é\r\nnext\rlast\n")
		for _, tc := range []struct{ line, col, want int }{{1, 3, 2}, {2, 1, 4}, {3, 2, 10}, {4, 1, 14}} {
			got, ok := sourceOffset(data, lang, tc.line, tc.col)
			if !ok || got != tc.want {
				t.Errorf("%s offset(%d,%d) = %d,%v, want %d", lang, tc.line, tc.col, got, ok, tc.want)
			}
		}
	}
	if got, ok := sourceOffset([]byte("é\u2028next"), "typescript", 2, 1); !ok || got != 5 {
		t.Fatalf("TS Unicode line separator = %d,%v", got, ok)
	}
	p := pythonParsers(t)
	src := "text = 'a\u2028b'\r\ndef function():\r    return 'é'\r\n"
	f := p.extractOne("newlines.py", []byte(src))
	d := declaration(t, f, "function")
	if f.Partial || d.Start.Line != 2 || src[d.Start.Offset:d.End.Offset] != "def function():\r    return 'é'" {
		t.Fatalf("Python universal newlines = %+v", f)
	}
	bom := p.extractOne("bom.py", []byte("\ufeffdef function(): pass\n"))
	if bom.Partial || declaration(t, bom, "function").Start.Offset != 3 || declaration(t, bom, "function").Start.Column != 4 {
		t.Fatalf("UTF-8 BOM = %+v", bom)
	}
}

func TestPythonSourceLayoutNamespaceAndStubFreshness(t *testing.T) {
	pythonParsers(t)
	db := database(t)
	root := t.TempDir()
	write(t, root, "src/pkg/__init__.py", "")
	write(t, root, "src/pkg/core.pyi", "class Value: ...\n")
	write(t, root, "ns/helper.py", "def help(): pass\n")
	write(t, root, "tests/main.py", "from pkg.core import Value\nfrom ns import helper\ndef run():\n    return Value()\n")
	syncIndex(t, db, "p", root)
	scope := resolve(t, db, "p", root, "tests/main.py", 4, 5)
	if scope.Partial || !reflect.DeepEqual(scope.Files, []string{"ns/helper.py", "src/pkg/__init__.py", "src/pkg/core.pyi", "tests/main.py"}) || !reflect.DeepEqual(scope.Symbols, []string{"tests/main.py:run"}) {
		t.Fatal(scope)
	}
	write(t, root, "src/pkg/core.py", "class NewValue: pass\n")
	scope = resolve(t, db, "p", root, "tests/main.py", 4, 5)
	if !scope.Partial || strings.Contains(strings.Join(scope.Files, ","), "core.pyi") {
		t.Fatalf("unindexed higher precedence Python module = %+v", scope)
	}
}

func TestTypeScriptReexportsJavaScriptSpecifiersAndSymlinks(t *testing.T) {
	typescriptParsers(t)
	db := database(t)
	root := t.TempDir()
	outside := t.TempDir()
	write(t, outside, "private.ts", "export function secret() {}\n")
	if err := os.Symlink(outside, filepath.Join(root, "outside")); err != nil {
		t.Skip("symlinks unavailable")
	}
	write(t, root, "lib/types.d.ts", "export interface Thing { run(): void; }\n")
	write(t, root, "lib/value.ts", "export const value = 1;\n")
	write(t, root, "index.ts", "export const root = 1;\n")
	write(t, root, "lib/main.ts", "import { root } from '../';\nexport function run() { return root; }\n")
	write(t, root, "main.ts", "export { value as renamed } from './lib/value.js';\nimport type { Thing } from './lib/types.d.ts';\nexport function run() { return import('./lib/value'); }\n")
	write(t, root, "unsafe.ts", "import { secret } from './outside/private';\nexport function run() {}\n")
	syncIndex(t, db, "p", root)
	if scope := resolve(t, db, "p", root, "lib/main.ts", 2, 10); scope.Partial || !reflect.DeepEqual(scope.Files, []string{"index.ts", "lib/main.ts"}) {
		t.Fatalf("root directory index = %+v", scope)
	}
	scope := resolve(t, db, "p", root, "main.ts", 3, 10)
	if scope.Partial || !reflect.DeepEqual(scope.Files, []string{"lib/types.d.ts", "lib/value.ts", "main.ts"}) || !reflect.DeepEqual(scope.Symbols, []string{"main.ts:run"}) {
		t.Fatal(scope)
	}
	if scope := resolve(t, db, "p", root, "unsafe.ts", 2, 10); !scope.Partial || !reflect.DeepEqual(scope.Files, []string{"unsafe.ts"}) {
		t.Fatalf("external symlink = %+v", scope)
	}
	if n := count(t, db, `SELECT count(*) FROM code_files WHERE path LIKE 'outside/%'`); n != 0 {
		t.Fatal("external symlink was indexed")
	}
}

func TestPythonConflictingSearchRootsAndPackagePriority(t *testing.T) {
	pythonParsers(t)
	db, root := database(t), t.TempDir()
	write(t, root, "scripts/main.py", "import helper\ndef run(): return helper\n")
	write(t, root, "helper.py", "result=42\n")
	syncIndex(t, db, "p", root)
	check := func(partial bool, files ...string) {
		t.Helper()
		got := resolve(t, db, "p", root, "scripts/main.py", 2, 5)
		if got.Partial != partial || !reflect.DeepEqual(got.Files, files) {
			t.Errorf("want partial=%v files=%v; got %+v", partial, files, got)
		}
	}
	check(false, "helper.py", "scripts/main.py")
	write(t, root, "helper/__init__.py", "result=43\n")
	check(true, "scripts/main.py")
	syncIndex(t, db, "p", root)
	check(false, "helper/__init__.py", "scripts/main.py")
	write(t, root, "scripts/helper.py", "result=44\n")
	check(true, "scripts/main.py")
	syncIndex(t, db, "p", root)
	check(true, "scripts/main.py")
}

func TestImportTypeFreshness(t *testing.T) {
	typescriptParsers(t)
	db, root := database(t), t.TempDir()
	write(t, root, "main.ts", "export type Config = import('./config').Config;")
	write(t, root, "config.ts", "export interface Config { key:string; }")
	syncIndex(t, db, "p", root)
	if got := resolve(t, db, "p", root, "main.ts", 1, 15); got.Partial || !reflect.DeepEqual(got.Files, []string{"config.ts", "main.ts"}) {
		t.Error(got)
	}
	write(t, root, "config.ts", "export interface Config { val:number; }")
	if got := resolve(t, db, "p", root, "main.ts", 1, 15); !got.Partial || !reflect.DeepEqual(got.Files, []string{"main.ts"}) {
		t.Error(got)
	}
}

func TestTransientParserFailureRemainsRetryableAndImmutable(t *testing.T) {
	if _, err := os.Stat("/usr/bin/false"); err != nil {
		t.Skip("synthetic failing helper unavailable")
	}
	db := database(t)
	root := t.TempDir()
	write(t, root, "main.py", "def run(): pass\n")
	t.Setenv("WITHERDB_CODEINDEX_PYTHON", "/usr/bin/false")
	first := syncIndex(t, db, "p", root)
	if !first.Partial || first.Facts != 1 {
		t.Fatal(first)
	}
	second := syncIndex(t, db, "p", root)
	if !second.Partial || second.Parsed != 1 || second.Facts != 0 {
		t.Fatalf("failed parser was not retried immutably: %+v", second)
	}
	if n := count(t, db, `SELECT count(*) FROM code_facts`); n != 1 {
		t.Fatalf("fallback facts = %d", n)
	}
	if scope := resolve(t, db, "p", root, "main.py", 1, 5); !scope.Partial || len(scope.Symbols) != 0 {
		t.Fatal(scope)
	}
}
