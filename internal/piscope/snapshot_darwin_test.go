package piscope

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestSnapshotDarwinACL(t *testing.T) {
	root := worktree(t)
	put(t, root, "input", "same bytes and Unix mode")
	before := take(t, root, ".")
	f, err := os.Open(filepath.Join(root, "input"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	attrs := struct {
		Count, Reserved                       uint16
		Common, Volume, Directory, File, Fork uint32
	}{Count: 5, Common: unix.ATTR_CMN_EXTENDED_SECURITY}
	// An empty explicit ACL differs from the initial absent ACL. The temporary
	// file's owner still has its Unix-mode access; no user settings are touched.
	var acl [52]byte // attrreference (8) + kauth_filesec with zero ACEs (44)
	binary.NativeEndian.PutUint32(acl[0:4], 8)
	binary.NativeEndian.PutUint32(acl[4:8], 44)
	binary.NativeEndian.PutUint32(acl[8:12], 0x012cc16d) // KAUTH_FILESEC_MAGIC
	_, _, errno := unix.Syscall6(unix.SYS_FSETATTRLIST, f.Fd(), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&acl[0])), uintptr(len(acl)), 0, 0)
	runtime.KeepAlive(f)
	if errno != 0 {
		t.Fatal(errno)
	}
	if take(t, root, ".") == before {
		t.Fatal("ACL change was omitted")
	}
}
