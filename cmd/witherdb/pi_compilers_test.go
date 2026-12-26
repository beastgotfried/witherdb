package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNativePiCompilerRetries(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no physical snapshots")
	}
	sdk, node, compiler := os.Getenv("WITHERDB_PI_SDK"), os.Getenv("WITHERDB_CODEINDEX_NODE"), os.Getenv("WITHERDB_CODEINDEX_TYPESCRIPT")
	if sdk == "" || node == "" || compiler == "" {
		t.Skip("set WITHERDB_PI_SDK, WITHERDB_CODEINDEX_NODE and WITHERDB_CODEINDEX_TYPESCRIPT")
	}
	ctx, _, _, root, binary, settings := compiledFixture(t)
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Fatal("native Pi checks require npm alongside Node")
	}
	tsc := filepath.Join(filepath.Dir(compiler), "..", "..", ".bin")
	dirs := []string{tsc, filepath.Dir(node), filepath.Dir(goBin), filepath.Dir(npm), "/usr/bin", "/bin"}
	env := []string{"WITHERDB_PI_SDK=" + sdk, "WITHER_BIN=" + binary, "WITHERDB_CODEINDEX_NODE=" + node, "WITHERDB_CODEINDEX_TYPESCRIPT=" + compiler,
		"PATH=" + strings.Join(dirs, ":"), "HOME=" + root, "SHELL=/bin/bash", "TMPDIR=" + root, "GOPATH=" + filepath.Join(root, "gopath"), "npm_config_offline=true", "npm_config_update_notifier=false", "GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "CGO_ENABLED=0", "GOCACHE=" + filepath.Join(root, "cache")}
	for _, pair := range settings {
		if strings.HasPrefix(pair, "WITHERDB_DATABASE_URL=") || strings.HasPrefix(pair, "WITHERDB_RUNTIME_DIR=") {
			env = append(env, pair)
		}
	}
	invoke := func(bin string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = root
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", filepath.Base(bin), err, out)
		}
		t.Log(string(out))
	}
	invoke(binary, "migrate")
	invoke(binary, "integration", "install", "pi", "--dir", filepath.Join(root, "agent"), "--host-version", "1.10.0")
	src, err := os.ReadFile(filepath.Join(root, "agent", "extensions", "witherdb.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "generated.mjs"), src, 0600); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("testdata/pi_compilers.mjs")
	if err != nil {
		t.Fatal(err)
	}
	invoke(node, script)
}
