package piscope

import (
	"encoding/binary"
	"fmt"
	"hash"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Darwin ACLs are separate from the list of extended attributes. Read the
// documented ATTR_CMN_EXTENDED_SECURITY via the already confined descriptor.
// x/sys has no fgetattrlist wrapper; attrlist and attrreference match sys/attr.h.
func (s *scan) extendedPermissions(f *os.File) error {
	attrs := struct {
		Count, Reserved                       uint16
		Common, Volume, Directory, File, Fork uint32
	}{Count: 5, Common: unix.ATTR_CMN_EXTENDED_SECURITY}
	if s.acl == nil {
		s.acl = make([]byte, 8192) // Darwin ATTR_MAX_BUFFER; includes maximum ACL.
	}
	clear(s.acl)
	_, _, errno := unix.Syscall6(unix.SYS_FGETATTRLIST, f.Fd(), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&s.acl[0])), uintptr(len(s.acl)), unix.FSOPT_REPORT_FULLSIZE, 0)
	runtime.KeepAlive(f)
	if errno != 0 {
		return ErrUnknown
	}
	length := int64(binary.NativeEndian.Uint32(s.acl[:4]))
	if length > int64(len(s.acl)) {
		return ErrBudget
	}
	if length < 12 {
		return ErrUnknown
	}
	offset := int64(int32(binary.NativeEndian.Uint32(s.acl[4:8]))) + 4
	size := int64(binary.NativeEndian.Uint32(s.acl[8:12]))
	if size == 0 {
		writeString(s.digest, "")
		return nil
	}
	if offset < 12 || offset > length || size > length-offset {
		return ErrUnknown
	}
	if size > s.budget.total-s.bytes {
		return ErrBudget
	}
	writeString(s.digest, string(s.acl[offset:offset+size]))
	s.bytes += size
	return nil
}

func writePermissions(h hash.Hash, info os.FileInfo) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		writeUint(h, uint64(stat.Uid))
		writeUint(h, uint64(stat.Gid))
		writeUint(h, uint64(stat.Flags))
	}
}

func sameChange(a, b os.FileInfo) bool {
	x, ok := a.Sys().(*syscall.Stat_t)
	y, other := b.Sys().(*syscall.Stat_t)
	return ok && other && x.Ctimespec == y.Ctimespec && x.Uid == y.Uid && x.Gid == y.Gid && x.Nlink == y.Nlink
}

func compilerLinkStamp(parent *os.File, name string) (string, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFLNK {
		return "", ErrUnknown
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d:%d:%v:%v", stat.Dev, stat.Ino, stat.Mode, stat.Uid, stat.Gid, stat.Nlink, stat.Size, stat.Flags, stat.Mtim, stat.Ctim), nil
}
