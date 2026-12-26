//go:build darwin || linux

package piscope

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func openRoot(root string) (*os.File, error) {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrUnknown
	}
	for _, component := range strings.Split(strings.TrimPrefix(root, "/"), "/") {
		if component == "" {
			continue
		}
		next, err := unix.Openat(fd, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		unix.Close(fd)
		if err != nil {
			return nil, ErrUnknown
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), "."), nil
}

func openChild(parent *os.File, name string, directory bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(int(parent.Fd()), name, flags, 0)
	if err != nil {
		return nil, ErrUnknown
	}
	return os.NewFile(uintptr(fd), "."), nil
}

func readCompilerLink(parent *os.File, name string) (string, string, error) {
	before, err := compilerLinkStamp(parent, name)
	if err != nil {
		return "", "", ErrUnknown
	}
	var data [4097]byte
	n, err := unix.Readlinkat(int(parent.Fd()), name, data[:])
	if err != nil || n <= 0 || n >= len(data) {
		return "", "", ErrUnknown
	}
	after, err := compilerLinkStamp(parent, name)
	if err != nil || after != before {
		return "", "", ErrChanged
	}
	return string(data[:n]), before, nil
}
