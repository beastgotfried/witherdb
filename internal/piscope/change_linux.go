package piscope

import (
	"fmt"
	"hash"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Linux access/default ACLs are included by Flistxattr/Fgetxattr.
func (s *scan) extendedPermissions(*os.File) error { return nil }

func writePermissions(h hash.Hash, info os.FileInfo) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		writeUint(h, uint64(stat.Uid))
		writeUint(h, uint64(stat.Gid))
	}
}

func compilerLinkStamp(parent *os.File, name string) (string, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFLNK {
		return "", ErrUnknown
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d:%v:%v", stat.Dev, stat.Ino, stat.Mode, stat.Uid, stat.Gid, stat.Nlink, stat.Size, stat.Mtim, stat.Ctim), nil
}

func sameChange(a, b os.FileInfo) bool {
	x, ok := a.Sys().(*syscall.Stat_t)
	y, other := b.Sys().(*syscall.Stat_t)
	return ok && other && x.Ctim == y.Ctim && x.Uid == y.Uid && x.Gid == y.Gid && x.Nlink == y.Nlink
}
