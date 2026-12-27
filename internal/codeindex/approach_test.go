package codeindex

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

func TestTypeScriptApproachSyntax(t *testing.T) {
	p := typescriptParsers(t)
	all := []string{"fetch", "file-copy", "file-link", "file-read", "file-remove", "file-sync", "file-write", "http-server", "json-parse", "middleware", "mkdir", "rename", "xhr"}
	for _, ext := range []string{"ts", "tsx"} {
		for _, prefix := range []string{"", "api."} {
			src := "server.middlewares.use(handler); JSON.parse(value); new " + prefix + "XMLHttpRequest();\n"
			for _, name := range []string{"fetch", "createServer", "rename", "renameSync", "writeFile", "writeFileSync", "copyFile", "copyFileSync", "link", "linkSync", "fsync", "fsyncSync", "unlink", "unlinkSync", "rm", "rmSync", "readFile", "readFileSync", "mkdir", "mkdirSync"} {
				src += prefix + name + "(value);\n"
			}
			if ext == "tsx" {
				src += "const View = () => <div>{fetch(value)}</div>;\n"
			}
			f := p.extractOne("main."+ext, []byte(src))
			if f.Partial || !reflect.DeepEqual(f.Signals, all) {
				t.Fatalf("%s %q: %+v", ext, prefix, f)
			}
		}
	}
	for _, src := range []string{
		"// server.middlewares.use(fn); fetch('x'); new XMLHttpRequest();\nconst text = `JSON.parse(x); fs.rename(a,b);`;",
		"declare namespace API { const value: typeof fetch; function writeFile(): void; }\ninterface Shape { createServer(): void; readFile: typeof readFile; }\nfunction rename(): void {}",
		"interface Shape { [fetch(url)](): void; }\ntype Value = typeof JSON.parse;",
		"server.use(fn); middlewares.use(fn); server.middlewares; new Request(); const fetcher = fetch; const renamed = fs.rename;",
		"const jsx = <div>fetch('value'); JSON.parse(value);</div>;",
	} {
		f := p.extractOne("main.tsx", []byte(src))
		if f.Partial || len(f.Signals) != 0 {
			t.Fatalf("non-call evidence: %+v", f)
		}
	}
	f := p.extractOne("main.ts", []byte("(globalThis.fetch)('x'); fs['writeFileSync']('x',value); server['middlewares']['use'](fn); const run = () => JSON.parse(value);"))
	if f.Partial || !reflect.DeepEqual(f.Signals, []string{"fetch", "file-write", "json-parse", "middleware"}) {
		t.Fatal(f)
	}
}

func TestApproachImplementationAndSignalValidation(t *testing.T) {
	for _, name := range []string{"src/main.ts", "src/View.tsx", "src/contest.ts"} {
		if !implementation(name) {
			t.Fatal(name)
		}
	}
	for _, name := range []string{"main.go", "types.d.ts", "types.d.tsx", "test/main.ts", "tests/main.tsx", "src/__tests__/main.ts", "src/main.test.ts", "src/main.spec.tsx", "main_test.ts", "fixtures/main.ts"} {
		if implementation(name) {
			t.Fatal(name)
		}
	}
	f := sanitizeFacts(facts{Signals: []string{"xhr", "fetch", "fetch", "unknown"}}, 0)
	if !f.Partial || !reflect.DeepEqual(f.Signals, []string{"fetch", "xhr"}) {
		t.Fatal(f)
	}
	for _, commit := range []string{"", "HEAD", "/path/to/base", strings.Repeat("z", 40)} {
		if gitCommit(commit) {
			t.Fatal(commit)
		}
	}
}

func TestApproachCommittedGenerationEditsAndRemoval(t *testing.T) {
	typescriptParsers(t)
	db, root := database(t), repositoryFixture(t)
	write(t, root, "starter.ts", "fetch(url); JSON.parse(value);\n")
	write(t, root, "main.tsx", "export const run = () => <div/>;\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "starter")
	commit := runGit(t, root, "rev-parse", "HEAD")
	check := func(project, dir string, gen int64, wantBase string, want ...string) {
		t.Helper()
		base, signals, err := Approach(context.Background(), db, project, dir, gen)
		if err != nil || base != wantBase || !reflect.DeepEqual(signals, want) {
			t.Fatalf("Approach(%s,%d) = %q,%v,%v; want %q,%v", project, gen, base, signals, err, wantBase, want)
		}
	}
	first := syncIndex(t, db, "p", root)
	check("p", root, first.Generation, commit)
	write(t, root, "main.tsx", "export const run = () => { server.middlewares.use(fn); fetch(url); JSON.parse(value); return new globalThis.XMLHttpRequest(); };\n")
	write(t, root, "tests/main.ts", "fs.rename(a,b); fs.writeFile(a,b); createServer(fn);\n")
	write(t, root, "main.spec.tsx", "fs.copyFile(a,b);\n")
	write(t, root, "types.d.ts", "declare function mkdir(): void;\n")
	edited := syncIndex(t, db, "p", root)
	check("p", root, edited.Generation, commit, "middleware", "xhr")
	check("p", root, first.Generation, "")
	check("other", root, edited.Generation, "")
	check("p", t.TempDir(), edited.Generation, "")
	// Unpublished worktree bytes cannot alter the requested committed generation.
	write(t, root, "main.tsx", "fs.rename(a,b);\n")
	check("p", root, edited.Generation, commit, "middleware", "xhr")
	changed := syncIndex(t, db, "p", root)
	check("p", root, changed.Generation, commit, "rename")
	again := syncIndex(t, db, "p", root)
	if again.Parsed != 0 {
		t.Fatalf("unchanged facts reparsed: %+v", again)
	}
	check("p", root, again.Generation, commit, "rename")
	if err := os.Remove(filepath.Join(root, "main.tsx")); err != nil {
		t.Fatal(err)
	}
	removed := syncIndex(t, db, "p", root)
	// Sync conservatively marks a missing tracked path partial; stale signals
	// must disappear even when that means withholding the base as well.
	check("p", root, removed.Generation, "")
	check("p", root, changed.Generation, "")
}

func TestApproachRejectsIncompleteStaleAndOversizedEvidence(t *testing.T) {
	typescriptParsers(t)
	db, root := database(t), repositoryFixture(t)
	write(t, root, "main.ts", "export function run() {}\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "starter")
	write(t, root, "main.ts", "fetch(url);\n")
	report := syncIndex(t, db, "p", root)
	check := func(want bool) {
		t.Helper()
		base, signals, err := Approach(context.Background(), db, "p", root, report.Generation)
		if err != nil || (base != "") != want || want && !reflect.DeepEqual(signals, []string{"fetch"}) || !want && len(signals) != 0 {
			t.Fatalf("Approach = %q %v %v, want evidence=%v", base, signals, err, want)
		}
	}
	check(true)
	node := os.Getenv("WITHERDB_CODEINDEX_NODE")
	t.Setenv("WITHERDB_CODEINDEX_NODE", "")
	check(false)
	t.Setenv("WITHERDB_CODEINDEX_NODE", node)
	if _, err := db.Exec(`UPDATE code_facts SET parser_version='stale:'||parser_version WHERE language='typescript'`); err != nil {
		t.Fatal(err)
	}
	check(false)
	report = syncIndex(t, db, "p", root)
	check(true)
	write(t, root, "broken.ts", "function broken( {")
	report = syncIndex(t, db, "p", root)
	check(false)
	if err := os.Remove(filepath.Join(root, "broken.ts")); err != nil {
		t.Fatal(err)
	}
	report = syncIndex(t, db, "p", root)
	check(true)
	// A skipped file changes completeness even when indexed hashes do not change.
	write(t, root, "large.txt", strings.Repeat("x", maxFileBytes+1))
	report = syncIndex(t, db, "p", root)
	check(false)
	report = syncIndex(t, db, "p", root)
	check(false)
	if err := os.Remove(filepath.Join(root, "large.txt")); err != nil {
		t.Fatal(err)
	}
	report = syncIndex(t, db, "p", root)
	check(true)
	if _, err := db.Exec(`UPDATE code_facts SET facts=jsonb_set(facts,'{signals}','["unknown"]') WHERE language='typescript'`); err != nil {
		t.Fatal(err)
	}
	check(false)
	if _, err := db.Exec(`UPDATE code_facts SET facts=jsonb_set(facts,'{signals}',to_jsonb(repeat('x',3000))) WHERE language='typescript'`); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestApproachRejectsOversizedStarterAndUnknownBase(t *testing.T) {
	typescriptParsers(t)
	db, root := database(t), repositoryFixture(t)
	write(t, root, "large.ts", strings.Repeat(" ", maxFileBytes+1))
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "oversized starter")
	write(t, root, "large.ts", "fetch(url);\n")
	for i := 0; i < 2; i++ {
		r := syncIndex(t, db, "p", root)
		base, signals, err := Approach(context.Background(), db, "p", root, r.Generation)
		if err != nil || base != "" || len(signals) != 0 {
			t.Fatalf("oversized starter: %+v %q %v %v", r, base, signals, err)
		}
	}
	for _, git := range []bool{false, true} {
		dir := t.TempDir()
		if git {
			runGit(t, dir, "init", "-q")
		}
		write(t, dir, "main.ts", "fetch(url);\n")
		r := syncIndex(t, db, "p", dir)
		base, signals, err := Approach(context.Background(), db, "p", dir, r.Generation)
		if err != nil || base != "" || len(signals) != 0 {
			t.Fatalf("unknown base: %q %v %v", base, signals, err)
		}
	}
}

func TestApproachCapsFactQuery(t *testing.T) {
	typescriptParsers(t)
	db, root := database(t), repositoryFixture(t)
	write(t, root, "main.ts", "export function run() {}\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "starter")
	write(t, root, "main.ts", "fetch(url);\n")
	r := syncIndex(t, db, "p", root)
	canonical, err := canonicalRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO code_files(project,root,path,directory,fact_id,overlay,deleted)
 SELECT project,root,'extra/'||n||'.ts','extra',fact_id,true,false FROM code_files CROSS JOIN generate_series(1,$3::int) n
 WHERE project=$1 AND root=$2 AND path='main.ts'`, "p", privacy.PathID(canonical), maxApproachFiles)
	if err != nil {
		t.Fatal(err)
	}
	base, signals, err := Approach(context.Background(), db, "p", root, r.Generation)
	if err != nil || base != "" || len(signals) != 0 {
		t.Fatalf("capped query: %q %v %v", base, signals, err)
	}
}
