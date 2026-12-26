package piscope

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var (
	ErrUnknown = errors.New("cannot establish complete local worktree state")
	ErrBudget  = errors.New("local worktree snapshot budget exceeded")
	ErrChanged = errors.New("local worktree changed during snapshot")
)

type limits struct {
	entries, depth int
	file, total    int64
	duration       time.Duration
	bytecodeDir    string
	bytecodeStem   string
}

var snapshotLimits = limits{entries: 4096, depth: 32, file: 16 << 20, total: 32 << 20, duration: 200 * time.Millisecond}

// Snapshot hashes the entire local worktree, including hidden, ignored and
// untracked files, permissions, extended attributes, names, empty directories,
// configuration, data, and caches. dir must be an existing relative directory;
// it never narrows traversal, since code can read sibling inputs.
// Only root .git metadata (a file or directory) is excluded. Commands reading
// that metadata or any input outside root need additional evidence from the
// caller. Symlinks and special files anywhere else make the scope unknown.
//
// Discovery uses no Git commands, environment variables, ignore rules or ASTs.
// On Darwin/Linux, every open is relative to an open directory descriptor with
// NOFOLLOW; root and its ancestors must therefore be physical directories.
// Other platforms return ErrUnknown. Two complete reads must agree,
// including identity and change metadata used only for race detection. This
// detects ordinary concurrent edits, but cannot provide an atomic filesystem
// snapshot or prevent edits after return; callers still need pre/post evidence.
//
// Each pass is limited to 4096 entries, depth 32, 16 MiB per file and 32 MiB
// total contents and metadata, with 64 KiB of extended attributes per entry.
// Both passes share a 200 ms deadline, checked between reads.
// A stalled OS read cannot be preempted by a Go context. Budgets never produce
// partial evidence. The result is a 64-character lowercase hexadecimal digest;
// neither errors nor the digest expose paths, contents or OS error details.
func Snapshot(ctx context.Context, root, dir string) (string, error) {
	return snapshot(ctx, root, dir, snapshotLimits)
}

func snapshot(ctx context.Context, root, dir string, budget limits) (string, error) {
	return capture(ctx, root, dir, budget, nil)
}

func capture(ctx context.Context, root, dir string, budget limits, sources map[string]string) (string, error) {
	return captureSelected(ctx, root, dir, budget, sources, nil, nil, nil)
}

// selectFile and include are package-owned policies, never ignore rules supplied
// by a project. Compiler snapshots use the same confined reads as Snapshot.
func captureSelected(ctx context.Context, root, dir string, budget limits, sources map[string]string, selectFile func(string) bool, include func(string, bool) bool, linkPolicy func(string) bool) (string, error) {
	if !filepath.IsAbs(root) || len(root) > 4096 || len(dir) > 4096 || strings.ContainsAny(root+dir, "\x00\r\n") || !filepath.IsLocal(dir) {
		return "", ErrUnknown
	}
	for _, component := range strings.Split(filepath.ToSlash(root), "/") {
		if component == ".." {
			return "", ErrUnknown
		}
	}
	for _, component := range strings.Split(filepath.ToSlash(dir), "/") {
		if component == ".." || component == ".git" {
			return "", ErrUnknown
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, budget.duration)
	defer cancel()
	root = filepath.Clean(root)
	var previous string
	var stamps []os.FileInfo
	for pass := 0; pass < 2; pass++ {
		f, err := openRoot(root)
		if err != nil {
			return "", ErrUnknown
		}
		s := scan{ctx: ctx, budget: budget, digest: sha256.New(), dir: filepath.ToSlash(filepath.Clean(dir)), buffer: make([]byte, 32<<10), selectFile: selectFile, include: include, linkPolicy: linkPolicy, root: f}
		if pass == 0 {
			s.sources = sources
		}
		writeString(s.digest, "pi-local-worktree-v1")
		err = s.walk(f, ".", 0)
		f.Close()
		if err != nil {
			return "", err
		}
		if !s.foundDir {
			return "", ErrUnknown
		}
		actual := hex.EncodeToString(s.digest.Sum(nil))
		if pass == 1 {
			if previous != actual || len(stamps) != len(s.stamps) {
				return "", ErrChanged
			}
			for i := range stamps {
				if !sameInfo(stamps[i], s.stamps[i]) {
					return "", ErrChanged
				}
			}
		}
		previous, stamps = actual, s.stamps
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return previous, nil
}

type scan struct {
	ctx         context.Context
	budget      limits
	digest      hash.Hash
	dir         string
	foundDir    bool
	entries     int
	bytes       int64
	buffer      []byte
	acl         []byte
	stamps      []os.FileInfo
	sources     map[string]string
	sourceBytes int
	selectFile  func(string) bool
	include     func(string, bool) bool
	linkPolicy  func(string) bool
	root        *os.File
}

func (s *scan) walk(f *os.File, name string, depth int) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.entries++
	if s.entries > s.budget.entries || depth > s.budget.depth || len(name) > 4096 {
		return ErrBudget
	}
	before, err := f.Stat()
	if err != nil || !before.IsDir() && !before.Mode().IsRegular() {
		return ErrUnknown
	}
	s.stamps = append(s.stamps, before)
	// Isolated py_compile writes its own output even with -B. Traverse the
	// output directory to detect unexpected inputs, without hashing its creation.
	if before.IsDir() && name == s.budget.bytecodeDir {
		if name == s.dir {
			s.foundDir = true
		}
		if err := s.directory(f, name, depth); err != nil {
			return err
		}
		after, err := f.Stat()
		if err != nil || !sameInfo(before, after) {
			return ErrChanged
		}
		return nil
	}
	writeString(s.digest, name)
	writeUint(s.digest, uint64(before.Mode()))
	writePermissions(s.digest, before)
	if err := s.attributes(f); err != nil {
		return err
	}
	if before.IsDir() {
		if name == s.dir {
			s.foundDir = true
		}
		if err := s.directory(f, name, depth); err != nil {
			return err
		}
	} else {
		if before.Size() < 0 || before.Size() > s.budget.file || before.Size() > s.budget.total-s.bytes {
			return ErrBudget
		}
		writeUint(s.digest, uint64(before.Size()))
		var source *strings.Builder
		if s.sources != nil {
			if s.selectFile == nil && pytestConfig(filepath.Base(name)) {
				return ErrUnknown
			}
			selected := strings.HasSuffix(strings.ToLower(name), ".py")
			if s.selectFile != nil {
				selected = s.selectFile(name)
			}
			if selected {
				maxFiles, maxBytes := 64, int64(65536)
				if s.selectFile != nil {
					maxFiles, maxBytes = s.budget.entries, s.budget.file
				}
				if len(s.sources) >= maxFiles || before.Size() > maxBytes {
					return ErrBudget
				}
				source = new(strings.Builder)
			}
		}
		var size int64
		for {
			if err := s.ctx.Err(); err != nil {
				return err
			}
			n, err := f.Read(s.buffer)
			size += int64(n)
			s.bytes += int64(n)
			if size > before.Size() || s.bytes > s.budget.total {
				return ErrChanged
			}
			s.digest.Write(s.buffer[:n])
			if source != nil {
				s.sourceBytes += n
				if s.selectFile == nil && s.sourceBytes > 256<<10 {
					return ErrBudget
				}
				source.Write(s.buffer[:n])
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return ErrUnknown
			}
		}
		if size != before.Size() {
			return ErrChanged
		}
		if source != nil {
			s.sources[name] = source.String()
		}
	}
	after, err := f.Stat()
	if err != nil || !sameInfo(before, after) {
		return ErrChanged
	}
	return nil
}

func (s *scan) directory(f *os.File, parent string, depth int) error {
	// Bound allocation even for huge directories: ReadDir(-1) is not safe here.
	var entries []os.DirEntry
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		batch, err := f.ReadDir(128)
		entries = append(entries, batch...)
		if len(entries)+s.entries > s.budget.entries {
			return ErrBudget
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return ErrUnknown
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		base := entry.Name()
		if parent == "." && base == ".git" {
			// Git internals are an explicit noninput; never open a gitdir link.
			if entry.Type() != 0 && !entry.IsDir() {
				return ErrUnknown
			}
			continue
		}
		name := base
		if parent != "." {
			name = parent + "/" + base
		}
		if parent == s.budget.bytecodeDir && entry.Type() == 0 && strings.HasPrefix(base, s.budget.bytecodeStem+".cpython-") && strings.HasSuffix(base, ".pyc") {
			continue
		}
		if s.include != nil && !s.include(name, entry.IsDir()) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 && s.linkPolicy != nil && s.linkPolicy(name) {
			target, stamp, err := readCompilerLink(f, base)
			if err != nil {
				return err
			}
			if path.IsAbs(target) || strings.ContainsAny(target, "\\\x00\r\n") {
				return ErrUnknown
			}
			target = path.Join(path.Dir(name), target)
			if !filepath.IsLocal(target) || strings.Contains("/"+target+"/", "/.git/") {
				return ErrUnknown
			}
			child, err := openRelativeFile(s.root, target)
			if err != nil {
				return ErrUnknown
			}
			writeString(s.digest, "pi-local-executable-link-v1")
			writeString(s.digest, stamp)
			writeString(s.digest, target)
			err = s.walk(child, name, depth+1)
			child.Close()
			if err != nil {
				return err
			}
			_, after, err := readCompilerLink(f, base)
			if err != nil || after != stamp {
				return ErrChanged
			}
			continue
		}
		if !filepath.IsLocal(base) || base == "." || strings.ContainsAny(base, "/\\") || entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() && entry.Type() != 0 {
			return ErrUnknown
		}
		child, err := openChild(f, base, entry.IsDir())
		if err != nil {
			return ErrUnknown
		}
		err = s.walk(child, name, depth+1)
		child.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func openRelativeFile(root *os.File, name string) (*os.File, error) {
	parts := strings.Split(name, "/")
	parent := root
	for _, part := range parts[:len(parts)-1] {
		next, err := openChild(parent, part, true)
		if parent != root {
			parent.Close()
		}
		if err != nil {
			return nil, ErrUnknown
		}
		parent = next
	}
	f, err := openChild(parent, parts[len(parts)-1], false)
	if parent != root {
		parent.Close()
	}
	if err != nil {
		return nil, ErrUnknown
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, ErrUnknown
	}
	return f, nil
}

func writeString(h hash.Hash, s string) {
	writeUint(h, uint64(len(s)))
	h.Write([]byte(s))
}

func writeUint(h hash.Hash, n uint64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], n)
	h.Write(b[:])
}

func sameInfo(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && sameChange(a, b)
}
