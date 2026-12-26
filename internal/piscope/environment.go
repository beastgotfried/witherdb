package piscope

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The daemon's environment may belong to a different Pi session. Only the
// digest of the local hook environment crosses this boundary.
func Environment(action string) string {
	plan := Analyze(action)
	if !plan.Eligible || !strings.HasPrefix(plan.Summary, "pytest") {
		return ""
	}
	for _, key := range []string{"PYTEST_ADDOPTS", "PYTEST_PLUGINS", "PYTHONPATH", "PYTHONHOME", "PYTHONPYCACHEPREFIX", "BASH_ENV", "ENV", "CDPATH"} {
		if os.Getenv(key) != "" {
			return ""
		}
	}
	name := strings.Fields(action)[0]
	executable, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(executable) {
		return ""
	}
	bin, err := filepath.EvalSymlinks(filepath.Dir(executable))
	if err != nil {
		return ""
	}
	root := filepath.Dir(bin)
	h := sha256.New()
	python := filepath.Join(bin, name)
	if name == "pytest" {
		script, err := smallFile(executable)
		if err != nil || len(script) > 4096 || !bytes.HasPrefix(script, []byte("#!/")) || !bytes.Contains(script, []byte("from pytest import console_main")) {
			return ""
		}
		line, _, ok := bytes.Cut(script, []byte("\n"))
		if !ok {
			return ""
		}
		python = string(line[2:])
		if dir, err := filepath.EvalSymlinks(filepath.Dir(python)); err != nil || dir != bin {
			return ""
		}
		writeString(h, string(script))
	}
	if !bindFile(h, python) {
		return ""
	}
	cfg := filepath.Join(root, "pyvenv.cfg")
	config, err := smallFile(cfg)
	writeString(h, string(config))
	if err != nil || !bytes.Contains(config, []byte("include-system-site-packages = false")) {
		return ""
	}
	// Installed packages, compiled extensions and plugin metadata are inputs too.
	limits := snapshotLimits
	limits.duration = 650 * time.Millisecond
	packages, err := snapshot(context.Background(), filepath.Join(root, "lib"), ".", limits)
	if err != nil {
		return ""
	}
	writeString(h, packages)
	vars := os.Environ()
	sort.Strings(vars)
	for _, pair := range vars {
		if strings.HasPrefix(pair, "BASH_FUNC_") {
			return ""
		}
		writeString(h, pair)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func smallFile(name string) ([]byte, error) {
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return nil, ErrUnknown
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, ErrUnknown
	}
	after, err := f.Stat()
	if err != nil || !sameInfo(info, after) {
		return nil, ErrUnknown
	}
	return data, nil
}

func bindFile(h hash.Hash, name string) bool {
	physical, err := filepath.EvalSymlinks(name)
	if err != nil {
		return false
	}
	info, err := os.Stat(physical)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 32<<20 {
		return false
	}
	f, err := os.Open(physical)
	if err != nil {
		return false
	}
	defer f.Close()
	fmt.Fprintf(h, "pi-env-v2\x00%s\x00%s\x00%d\x00%d\x00%d\x00", name, physical, info.Size(), info.ModTime().UnixNano(), info.Mode())
	n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
	if err != nil || n != info.Size() {
		return false
	}
	after, err := f.Stat()
	return err == nil && sameInfo(info, after)
}
