// Package piscope describes a conservative subset of native Pi Bash actions and
// their local worktree state. Eligibility is not a claim that arbitrary test
// code is deterministic: the caller must also bind the execution environment.
package piscope

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Plan separates classification (useful for recording a failure) from the much
// narrower subset for which automatic local-state evidence is supported.
// Canonical is an opaque identity, not diagnostic text. Summary is safe to index.
type Plan struct {
	Tool, Canonical, Summary string
	Eligible                 bool
}

// Analyze never executes a shell, consults the environment, or expands words.
// Unsupported syntax retains a digest of the exact input as its identity. Only
// independent, understood pytest switches may be reordered; target order,
// executable spelling, and every other understood argument remain significant.
func Analyze(action string) Plan {
	sum := sha256.Sum256([]byte(action))
	p := Plan{Tool: "shell", Canonical: "pi-exact-v1:" + hex.EncodeToString(sum[:]), Summary: "shell action"}
	if len(action) == 0 || len(action) > 65536 {
		return p
	}
	words := strings.Fields(action)
	if len(words) == 0 {
		return p
	}
	args := words[1:]
	name := words[0]
	prefix := []string{name}
	if (name == "python" || name == "python3") && len(args) >= 2 && args[0] == "-m" && args[1] == "pytest" {
		prefix = append(prefix, "-m", "pytest")
		name, args = "pytest", args[2:]
	}
	switch name {
	case "pytest":
		p.Tool, p.Summary = "test", "pytest local tests"
	case "go":
		if len(args) == 0 {
			return p
		}
		switch args[0] {
		case "test":
			p.Tool, p.Summary = "test", "go test packages"
		case "build":
			p.Tool, p.Summary = "build", "go build packages"
		case "vet":
			p.Tool, p.Summary = "lint", "go vet packages"
		default:
			return p
		}
	case "make":
		if len(args) == 1 && (args[0] == "test" || args[0] == "build" || args[0] == "lint") {
			p.Tool, p.Summary = args[0], "make "+args[0]+" target"
		}
	case "tsc", "gcc", "g++", "clang", "rustc":
		p.Tool, p.Summary = "build", name+" build"
	case "npm", "pnpm", "yarn", "bun":
		if len(args) > 0 {
			sub := args[0]
			if sub == "run" && len(args) > 1 {
				sub = args[1]
			}
			switch sub {
			case "test":
				p.Tool, p.Summary = "test", name+" test script"
			case "build":
				p.Tool, p.Summary = "build", name+" build script"
			case "lint":
				p.Tool, p.Summary = "lint", name+" lint script"
			}
		}
	case "cargo":
		if len(args) > 0 {
			switch args[0] {
			case "test":
				p.Tool, p.Summary = "test", "cargo test"
			case "build", "check":
				p.Tool, p.Summary = "build", "cargo "+args[0]
			case "clippy", "fmt":
				p.Tool, p.Summary = "lint", "cargo "+args[0]
			}
		}
	case "ruff", "eslint", "pylint", "flake8", "mypy", "golangci-lint", "staticcheck":
		p.Tool, p.Summary = "lint", name+" lint"
	case "jest", "vitest":
		p.Tool, p.Summary = "test", name+" tests"
	}
	// This is deliberately not a shell parser. Even harmless quoting is outside
	// the eligible grammar, as are expansions, assignments, globs and operators.
	if !simpleWords(action) {
		return p
	}
	var canonical, targets []string
	var ok bool
	switch name {
	case "pytest":
		canonical, targets, ok = pytestArgs(args)
		canonical = append(prefix, canonical...)
		if ok {
			p.Summary = pytestSummary(targets)
		}
	case "go":
		ok = goTestArgs(args)
		canonical = words
	}
	if ok {
		encoded, _ := json.Marshal(canonical)
		sum := sha256.Sum256(encoded)
		p.Canonical = "pi-argv-v1:" + hex.EncodeToString(sum[:])
		p.Eligible = true
	}
	return p
}

func simpleWords(action string) bool {
	for _, c := range action {
		if c == ' ' || c == '\t' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_./:-=", c) {
			continue
		}
		return false
	}
	return true
}

func pytestArgs(args []string) ([]string, []string, bool) {
	seen := map[string]bool{}
	var options, targets []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-q", "-v", "-x", "--disable-warnings", "--strict-markers", "--strict-config":
			if seen[a] || a == "-q" && seen["-v"] || a == "-v" && seen["-q"] {
				return nil, nil, false
			}
			seen[a] = true
			options = append(options, a)
		case "-p":
			// Loading arbitrary plugins can introduce unknown command semantics.
			if seen[a] || i+1 == len(args) || args[i+1] != "no:cacheprovider" {
				return nil, nil, false
			}
			seen[a] = true
			options = append(options, "-p no:cacheprovider")
			i++
		default:
			if !localTarget(a, false) {
				return nil, nil, false
			}
			targets = append(targets, a)
		}
	}
	sort.Strings(options)
	var canonical []string
	for _, option := range options {
		canonical = append(canonical, strings.Split(option, " ")...)
	}
	canonical = append(canonical, targets...)
	return canonical, targets, true
}

func goTestArgs(args []string) bool {
	if len(args) == 0 || args[0] != "test" {
		return false
	}
	seen := map[string]bool{}
	for _, a := range args[1:] {
		switch a {
		case "-race", "-v", "-short", "-failfast", "-count=1":
			if seen[a] {
				return false
			}
			seen[a] = true
		default:
			// Bare import paths may select downloaded packages. Only explicit
			// relative packages, with Go's /... wildcard, are understood here.
			if !localTarget(a, true) {
				return false
			}
		}
	}
	return true
}

func localTarget(s string, goPackage bool) bool {
	if s == "" || strings.HasPrefix(s, "-") || strings.ContainsAny(s, ":=") || strings.HasPrefix(s, "/") || strings.Contains(s, "//") {
		return false
	}
	if goPackage {
		if s != "." && !strings.HasPrefix(s, "./") {
			return false
		}
		s = strings.TrimSuffix(s, "/...")
	}
	for _, part := range strings.Split(s, "/") {
		if part == ".." || part == "..." || part == ".git" {
			return false
		}
	}
	return path.Clean(s) != ".."
}

var summaryTarget = regexp.MustCompile(`^(test_[a-z_]{1,40}|[a-z_]{1,40}_test)\.py$`)

// Diagnostic labels use a fixed technical vocabulary. A syntactically valid
// basename can still contain a person's name or an arbitrary secret.
var summaryWords = map[string]bool{
	"test": true, "total": true, "api": true, "auth": true, "cache": true,
	"config": true, "data": true, "db": true, "errors": true, "integration": true,
	"math": true, "parser": true, "request": true, "response": true, "scope": true,
	"server": true, "unit": true, "utils": true,
}

func safeBasename(base string) bool {
	if !summaryTarget.MatchString(base) {
		return false
	}
	for _, word := range strings.Split(strings.TrimSuffix(base, ".py"), "_") {
		if !summaryWords[word] {
			return false
		}
	}
	return true
}

func pytestSummary(targets []string) string {
	// Keep known technical basenames searchable, without directories, node
	// selectors, arbitrary arguments, numbers or free-form names.
	parts := []string{"pytest"}
	for _, target := range targets {
		base := path.Base(target)
		if safeBasename(base) && len(strings.Join(parts, " "))+1+len(base) <= 128 {
			parts = append(parts, base)
		}
	}
	if len(parts) == 1 {
		return "pytest local tests"
	}
	return strings.Join(parts, " ")
}
