//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package daemon

import (
	"errors"
	"os"
	"os/exec"
)

func tryLock(*os.File) (bool, error) {
	return false, errors.New("witherd OS locking is unsupported on this platform")
}
func detach(*exec.Cmd)                            {}
func openDiscovery(path string) (*os.File, error) { return os.Open(path) }
func checkPrivate(string, os.FileInfo) error      { return nil }
