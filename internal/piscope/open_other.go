//go:build !darwin && !linux

package piscope

import (
	"hash"
	"os"
)

// Unsupported systems must not fall back to a racy path-based traversal.
func openRoot(string) (*os.File, error)                         { return nil, ErrUnknown }
func openChild(*os.File, string, bool) (*os.File, error)        { return nil, ErrUnknown }
func sameChange(os.FileInfo, os.FileInfo) bool                  { return false }
func writePermissions(hash.Hash, os.FileInfo)                   {}
func (s *scan) attributes(*os.File) error                       { return ErrUnknown }
func readCompilerLink(*os.File, string) (string, string, error) { return "", "", ErrUnknown }
