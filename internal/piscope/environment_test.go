package piscope

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no physical snapshots")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "bin")
	for _, key := range []string{"PYTEST_ADDOPTS", "PYTEST_PLUGINS", "PYTHONPATH", "PYTHONHOME", "PYTHONPYCACHEPREFIX", "BASH_ENV", "ENV", "CDPATH"} {
		t.Setenv(key, "")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "lib"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pyvenv.cfg"), []byte("include-system-site-packages = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "pytest")
	t.Setenv("PATH", dir)
	if Environment("pytest") != "" {
		t.Fatal("missing executable bound")
	}
	write := func(data string) {
		if err := os.WriteFile(name, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "python"), []byte("test interpreter"), 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!" + filepath.Join(dir, "python") + "\nfrom pytest import console_main\n#"
	write(script + "one")
	first := Environment("pytest -q")
	if len(first) != 64 || first != Environment("pytest") || Environment("curl") != "" {
		t.Fatal("invalid environment identity")
	}
	t.Setenv("TEST_MODE", "offline")
	second := Environment("pytest")
	if first == second {
		t.Fatal("ignored environment change")
	}
	st, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	write(script + "two")
	if err := os.Chtimes(name, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if second == Environment("pytest") {
		t.Fatal("ignored executable replacement")
	}
	third := Environment("pytest")
	if err := os.WriteFile(filepath.Join(root, "lib", "plugin.py"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if third == Environment("pytest") {
		t.Fatal("ignored installed package")
	}
	t.Setenv("PYTEST_ADDOPTS", "-c ../pytest.ini")
	if Environment("pytest") != "" {
		t.Fatal("ignored external configuration")
	}
}
