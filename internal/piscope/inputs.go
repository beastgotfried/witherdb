package piscope

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed inputs.py
var inspectPython string

var configs = []string{".pytest.ini", "pytest.ini", "pytest.toml", ".pytest.toml", "pyproject.toml", "tox.ini", "setup.py", "setup.cfg"}

func pytestConfig(name string) bool {
	for _, c := range configs {
		if strings.EqualFold(name, c) {
			return true
		}
	}
	return false
}

// ExecutionSnapshot inspects only bytes from the descriptor-confined digest.
// A local command line alone says nothing about a test's input boundary.
// Compiler families describe source state, not the outcome of running tests:
// callers must also bind EnvironmentAt and verify compiler-phase diagnostics.
// Plain Go test is unknown if any local _test.go exists; Go test -json requires
// the caller to verify structured compiler provenance without runtime events.
// Pytest retains its separate closed-assertion and external-input restrictions.
func ExecutionSnapshot(ctx context.Context, root, dir string, plan Plan) (string, error) {
	if !plan.Eligible {
		return "", ErrUnknown
	}
	if plan.Family != FamilyPytest {
		digest, _, err := compilerSnapshot(ctx, root, dir, plan)
		return digest, err
	}
	for parent := filepath.Dir(root); ; parent = filepath.Dir(parent) {
		for _, name := range append([]string{"conftest.py"}, configs...) {
			if _, err := os.Lstat(filepath.Join(parent, name)); !os.IsNotExist(err) {
				return "", ErrUnknown
			}
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	sources := make(map[string]string)
	digest, err := capture(ctx, root, dir, snapshotLimits, sources)
	if err != nil {
		return "", err
	}
	if len(sources) == 0 {
		return "", ErrUnknown
	}
	for name, src := range sources {
		if !utf8.ValidString(src) || !utf8.ValidString(name) {
			return "", ErrUnknown
		}
	}
	data, err := json.Marshal(sources)
	if err != nil {
		return "", ErrUnknown
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-I", "-S", "-B", "-c", inspectPython)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Dir = "/"
	cmd.Stdin = bytes.NewReader(data)
	if cmd.Run() != nil {
		return "", ErrUnknown
	}
	return digest, nil
}
