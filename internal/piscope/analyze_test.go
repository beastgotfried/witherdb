package piscope

import (
	"strings"
	"testing"
)

func TestAnalyzeClassification(t *testing.T) {
	for _, tt := range []struct {
		action, tool string
		eligible     bool
	}{
		{"pytest", "test", true},
		{"pytest -q -p no:cacheprovider test_total.py", "test", true},
		{"python -m pytest -q tests/test_total.py", "test", true},
		{"python3 -m pytest", "test", true},
		{"go test", "test", true},
		{"go test -race -count=1 ./...", "test", true},
		{"go test ./internal/gate ./internal/hooks -short", "test", true},
		{"go vet ./...", "lint", false},
		{"go build .", "build", false},
		{"npm test", "test", false},
		{"pnpm run lint", "lint", false},
		{"yarn build", "build", false},
		{"cargo check", "build", false},
		{"cargo test", "test", false},
		{"cargo clippy", "lint", false},
		{"ruff check .", "lint", false},
		{"eslint src", "lint", false},
		{"vitest run", "test", false},
		{"make test", "test", false},
		{"make upload", "shell", false},
		{"go test ./... && echo done", "test", false},
		{"tsc --noEmit", "build", false},
		{"curl https://example.invalid", "shell", false},
		{"sleep 1", "shell", false},
		{"bash -c pytest", "shell", false},
		{"", "shell", false},
	} {
		t.Run(tt.action, func(t *testing.T) {
			p := Analyze(tt.action)
			if p.Tool != tt.tool || p.Eligible != tt.eligible || p.Canonical == "" || p.Summary == "" {
				t.Fatalf("unexpected plan: %+v", p)
			}
			if len(p.Canonical) > 80 || strings.Contains(p.Canonical, "test_total.py") {
				t.Fatalf("identity contains raw action text or is unbounded: %q", p.Canonical)
			}
		})
	}
}

func TestPytestCanonicalEquivalences(t *testing.T) {
	for _, pair := range [][2]string{
		{"pytest -q -p no:cacheprovider test_total.py", "pytest -p no:cacheprovider -q test_total.py"},
		{"pytest -q test_total.py -p no:cacheprovider", "pytest -p no:cacheprovider test_total.py -q"},
		{"python -m pytest --strict-config -x tests", "python -m pytest -x --strict-config tests"},
		{" pytest\t-q test_total.py  ", "pytest -q test_total.py"},
	} {
		a, b := Analyze(pair[0]), Analyze(pair[1])
		if !a.Eligible || !b.Eligible || a.Canonical != b.Canonical {
			t.Fatalf("expected equivalent plans for %q and %q: %+v %+v", pair[0], pair[1], a, b)
		}
	}
	// Do not discard output switches, invocation spelling or target order.
	for _, pair := range [][2]string{
		{"pytest", "pytest -q"},
		{"pytest", "python -m pytest"},
		{"python -m pytest", "python3 -m pytest"},
		{"pytest -q a.py b.py", "pytest -q b.py a.py"},
		{"pytest -q -x a.py", "pytest -q a.py"},
		{"go test -race ./...", "go test ./..."},
		{"go test ./a ./b", "go test ./b ./a"},
	} {
		a, b := Analyze(pair[0]), Analyze(pair[1])
		if a.Canonical == b.Canonical {
			t.Fatalf("unsafe equivalence for %q and %q", pair[0], pair[1])
		}
	}
}

func TestAnalyzeRejectsUnknownSemantics(t *testing.T) {
	for _, action := range []string{
		"pytest --junitxml=result.xml", "pytest --basetemp=tmp", "pytest --cache-clear", "pytest --lf",
		"pytest -p custom", "pytest -p no:cacheprovider -p no:cacheprovider", "pytest -q -q",
		"pytest -q -v", "pytest -k 'test_a or test_b'", "pytest -o addopts=-x", "pytest --maxfail=1",
		"pytest --confcutdir=/tmp", "pytest @args.txt", "pytest /tmp/test_a.py", "pytest ../test_a.py",
		"pytest a/../../test_a.py", "pytest tests/test_a.py::test_case", "pytest tests/*.py", "pytest -- tests",
		"pytest -q >output", "pytest -q 2>&1", "pytest -q | cat", "pytest -q && true", "pytest -q; true",
		"pytest -q &", "pytest -q\ntrue", "pytest #comment", "pytest $(touch marker)", "pytest `id`",
		"pytest $TARGET", "pytest ${TARGET}", "pytest ~", "pytest <(cat file)", "pytest \\\n-q",
		"pytest 'test_a.py'", "pytest \"test_a.py\"", "pytest \x00test_a.py", "pytest -q\r",
		"ENV=value pytest", "env pytest", "cd tests && pytest", "command pytest", "./pytest -q",
		"go test -exec=wrapper .", "go test -args -token=secret", "go test -coverprofile=coverage.out .",
		"go test -c .", "go test -run TestA .", "go test -count=0 .", "go test example.invalid/pkg",
		"go test ../pkg", "go test ./../../pkg", "go test ./.../...", "go test -race -race .",
		"go test ./... && go vet ./...", "go test .git/objects", "pytest .git/config",
		strings.Repeat(" ", 65537),
	} {
		p := Analyze(action)
		if p.Eligible || !strings.HasPrefix(p.Canonical, "pi-exact-v1:") {
			t.Errorf("unexpectedly eligible: %q: %+v", action, p)
		}
		if p.Canonical != Analyze(action).Canonical || p.Canonical == Analyze(action+" ").Canonical {
			t.Errorf("unsupported input lost exact identity: %q", action)
		}
	}
}

func TestAnalyzePrivateSummary(t *testing.T) {
	if got := Analyze("pytest -q -p no:cacheprovider tests/test_total.py").Summary; got != "pytest test_total.py" {
		t.Fatalf("searchable summary = %q", got)
	}
	for _, action := range []string{
		"pytest --api-token=private-fixture-token", "pytest /Users/synthetic/person@example.invalid/test_total.py",
		"pytest tests/test_secret.py", "pytest tests/test_user_name.py", "pytest tests/test_123456789.py",
		"pytest tests/test_person_synthetic.py",
		"go test -args -password=private-fixture-token", "curl https://person:pass@example.invalid/",
		"pytest -q test_a.py; echo private-fixture-token", "pytest test_person@example.invalid.py",
	} {
		p := Analyze(action)
		if len(p.Summary) > 128 || strings.ContainsAny(p.Summary, "/@:=0123456789") || strings.Contains(p.Summary, "private") || strings.Contains(p.Summary, "person") {
			t.Errorf("unsafe summary for synthetic input: %+v", p)
		}
	}
}
