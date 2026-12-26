//go:build darwin || linux

package piscope

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestClosedPythonScope(t *testing.T) {
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("no system Python AST parser")
	}
	parent := worktree(t)
	root := filepath.Join(parent, "project")
	plan := Analyze("pytest -q test_total.py")
	check := func(want bool) {
		t.Helper()
		digest, err := ExecutionSnapshot(context.Background(), root, ".", plan)
		if (err == nil) != want || (digest != "") != want {
			t.Fatalf("scope %v: digest %q, err %v", want, digest, err)
		}
	}
	local := "from pathlib import Path\n\ndef test_total():\n    assert int(Path('dependency.txt').read_text()) == 42\n"
	for _, input := range []string{"../dependency.txt", "/tmp/input", ".git/HEAD", "a/../../input", "\\x2e./file"} {
		put(t, root, "test_total.py", "from pathlib import Path\nassert int(Path('"+input+"').read_text()) == 42")
		check(false)
	}
	for _, source := range []string{"assert open(name).read()", "import requests\nassert requests.get('url')", "import random\nassert random.random()", "from subprocess import run\nassert run('helper')", "assert open('a' + 'b').read()", "def test_foo(client):\n assert client.get()", "assert "} {
		put(t, root, "test_total.py", source)
		check(false)
	}
	put(t, root, "test_total.py", local)
	put(t, root, "dependency.txt", "41")
	check(true)
	put(t, root, "conftest.py", "def pytest_sessionstart(session):\n    print(open('../external').read())")
	check(false)
	put(t, root, "conftest.py", "def pytest_sessionfinish(session, code):\n    print(int(code))")
	check(true)
	put(t, parent, "pytest.ini", "[pytest]\n")
	check(false)
}
