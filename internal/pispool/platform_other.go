//go:build !darwin && !linux && !windows

package pispool

import "os"

// Fail closed where private ownership and process locks are not implemented.
func openFile(string, int) (*os.File, error) { return nil, ErrInvalid }
func checkPrivate(string, os.FileInfo) error { return ErrInvalid }
func tryLock(*os.File) (bool, error)         { return false, ErrInvalid }
func syncDir(string) error                   { return ErrInvalid }
