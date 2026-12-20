//go:build !darwin && !linux

package codeindex

import (
	"os"
	"path/filepath"
	"strings"
)

func openWithin(root, name string, directory bool) (*os.File, error) {
	full := root
	var expected os.FileInfo
	for _, component := range strings.Split(name, "/") {
		full = filepath.Join(full, component)
		info, err := os.Lstat(full)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, os.ErrNotExist
		}
		expected = info
	}
	if directory && !expected.IsDir() || !directory && !expected.Mode().IsRegular() {
		return nil, os.ErrNotExist
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	actual, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !os.SameFile(expected, actual) {
		f.Close()
		return nil, ErrChanged
	}
	return f, nil
}
