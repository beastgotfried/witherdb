package piscope

import (
	"hash"
	"os"
	"syscall"
)

// Linux access/default ACLs are included by Flistxattr/Fgetxattr.
func (s *scan) extendedPermissions(*os.File) error { return nil }

func writePermissions(h hash.Hash, info os.FileInfo) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		writeUint(h, uint64(stat.Uid))
		writeUint(h, uint64(stat.Gid))
	}
}

func sameChange(a, b os.FileInfo) bool {
	x, ok := a.Sys().(*syscall.Stat_t)
	y, other := b.Sys().(*syscall.Stat_t)
	return ok && other && x.Ctim == y.Ctim && x.Uid == y.Uid && x.Gid == y.Gid && x.Nlink == y.Nlink
}
