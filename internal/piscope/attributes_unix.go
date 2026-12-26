//go:build darwin || linux

package piscope

import (
	"os"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

const maxAttributes = 64 << 10

func (s *scan) attributes(f *os.File) error {
	size, err := unix.Flistxattr(int(f.Fd()), nil)
	if err != nil || size < 0 {
		return ErrUnknown
	}
	if size > maxAttributes || int64(size) > s.budget.total-s.bytes {
		return ErrBudget
	}
	data := make([]byte, size)
	n, err := unix.Flistxattr(int(f.Fd()), data)
	if err != nil || n != size {
		return ErrChanged
	}
	var names []string
	if size != 0 {
		if data[len(data)-1] != 0 {
			return ErrUnknown
		}
		names = strings.Split(string(data[:len(data)-1]), "\x00")
	}
	sort.Strings(names)
	writeUint(s.digest, uint64(len(names)))
	used := size
	s.bytes += int64(size)
	for _, name := range names {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		if name == "" {
			return ErrUnknown
		}
		size, err := unix.Fgetxattr(int(f.Fd()), name, nil)
		if err != nil || size < 0 {
			return ErrUnknown
		}
		if size > maxAttributes-used || int64(size) > s.budget.total-s.bytes {
			return ErrBudget
		}
		data := make([]byte, size)
		n, err := unix.Fgetxattr(int(f.Fd()), name, data)
		if err != nil || n != size {
			return ErrChanged
		}
		writeString(s.digest, name)
		writeString(s.digest, string(data))
		used += size
		s.bytes += int64(size)
	}
	return s.extendedPermissions(f)
}
