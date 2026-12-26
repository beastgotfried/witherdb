// Package pispool keeps bounded, private Pi observations pending local replay.
package pispool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/beastgotfried/witherdb/internal/gate"
)

const (
	MaxRecords     = 256
	MaxRecordBytes = 4096
	lockWait       = 200 * time.Millisecond
	spoolName      = "pi-spool"
)

var (
	ErrInvalid  = errors.New("invalid Pi spool record")
	ErrConflict = errors.New("Pi spool event ID conflicts with pending record")
	ErrFull     = errors.New("Pi spool capacity exceeded")
	ErrBusy     = errors.New("Pi spool lock busy")
	ErrCorrupt  = errors.New("Pi spool contains invalid data")
	hex64       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	branchID    = regexp.MustCompile(`^run-[0-9a-f]{32}$`)
	paths       = regexp.MustCompile(`\S*[/\\]\S*`)
	sessions    = regexp.MustCompile(`(?i)\bsession[ _-]?(?:id)?\s*[:=]\s*\S+`)
)

// Record contains normalized identity and diagnostic prose only. Callers must
// never supply raw actions, transcripts, or session IDs in diagnostic fields.
type Record struct {
	ProjectID, WorktreeID, Branch, EventID, Fingerprint, Kind, Tool, Summary, Evidence string
	Failed                                                                             bool
	Exact                                                                              string `json:",omitempty"`
	Succeeded                                                                          bool   `json:",omitempty"`
	ExitCode                                                                           *int
	OccurredAt                                                                         time.Time
}

func normalize(r Record) (Record, error) {
	r.OccurredAt = r.OccurredAt.UTC().Round(0)
	if !hex64.MatchString(r.ProjectID) || !hex64.MatchString(r.EventID) || !hex64.MatchString(r.Fingerprint) ||
		!strings.HasPrefix(r.WorktreeID, "path:") || !hex64.MatchString(strings.TrimPrefix(r.WorktreeID, "path:")) ||
		!branchID.MatchString(r.Branch) || (r.Kind != "CMD" && r.Kind != "EDIT") ||
		r.OccurredAt.IsZero() || r.OccurredAt.Year() < 1970 || r.OccurredAt.Year() > 9999 ||
		len(r.Summary) > 16384 || len(r.Evidence) > 16384 {
		return Record{}, ErrInvalid
	}
	switch r.Tool {
	case "test", "build", "lint", "shell", "other", "submit":
	default:
		return Record{}, ErrInvalid
	}
	if r.Exact != "" && !hex64.MatchString(r.Exact) || r.Succeeded && r.Failed || r.ExitCode != nil && (r.Failed && *r.ExitCode == 0 || r.Succeeded && *r.ExitCode != 0) {
		return Record{}, ErrInvalid
	}
	if r.ExitCode != nil && (*r.ExitCode < -1 || *r.ExitCode > 255) {
		return Record{}, ErrInvalid
	}
	r.Summary = diagnostic(r.Summary, 256)
	r.Evidence = diagnostic(r.Evidence, 512)
	return r, nil
}

func diagnostic(s string, limit int) string {
	// Redact credentials before bounding, including credentials beyond the excerpt.
	s = gate.Redact(s, 16384)
	s = sessions.ReplaceAllString(s, "[SESSION]")
	s = paths.ReplaceAllString(s, "[PATH]")
	return gate.Redact(strings.Join(strings.Fields(s), " "), limit)
}

// Enqueue durably publishes a record. Matching pending EventIDs are idempotent;
// conflicting payloads fail without replacing the original. Capacity never evicts
// valid records. Writer contention waits at most 200ms, or until ctx expires.
func Enqueue(ctx context.Context, dir string, r Record) error {
	r, err := normalize(r)
	if err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil || len(data) > MaxRecordBytes {
		return ErrInvalid
	}
	root, err := prepare(ctx, dir, true)
	if err != nil {
		return err
	}
	lock, err := acquire(ctx, root, "writer.lock", true)
	if err != nil {
		return err
	}
	defer lock.Close()
	entries, scanErr := scan(root, false)
	if scanErr != nil && !errors.Is(scanErr, ErrCorrupt) {
		return scanErr
	}
	path := filepath.Join(root, r.EventID+".json")
	old, err := readPrivate(path, MaxRecordBytes)
	if err == nil {
		var prior Record
		if decode(old, r.EventID+".json", &prior) == nil {
			prior.OccurredAt = r.OccurredAt
			comparable, _ := json.Marshal(prior)
			if bytes.Equal(comparable, data) {
				return scanErr
			}
		}
		return ErrConflict
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) >= MaxRecords {
		return ErrFull
	}
	if err := publish(root, r.EventID+".json", data); err != nil {
		return err
	}
	return scanErr
}

// Drain attempts up to limit records (clamped to MaxRecords) in circular EventID
// order, returning the number successfully delivered and durably removed. Failed
// deliveries remain pending. A durable cursor prevents one failed event starving
// later events. A separate drain lock prevents concurrent delivery; no writer
// lock is held during deliver. A crash after delivery can replay the same EventID.
func Drain(ctx context.Context, dir string, limit int, deliver func(context.Context, Record) error) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	if deliver == nil {
		return 0, ErrInvalid
	}
	if limit > MaxRecords {
		limit = MaxRecords
	}
	root, err := prepare(ctx, dir, false)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	drain, err := acquire(ctx, root, "drain.lock", false)
	if err != nil {
		return 0, err
	}
	defer drain.Close()
	writer, err := acquire(ctx, root, "writer.lock", true)
	if err != nil {
		return 0, err
	}
	entries, result := scan(root, true)
	if result != nil && !errors.Is(result, ErrCorrupt) {
		writer.Close()
		return 0, result
	}
	cursor, err := readPrivate(filepath.Join(root, "cursor"), 70)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		result = errors.Join(result, ErrCorrupt)
		cursor = nil
	}
	if len(cursor) > 0 && (len(cursor) != 69 || !hex64.MatchString(string(cursor[:64])) || string(cursor[64:]) != ".json") {
		result = errors.Join(result, ErrCorrupt)
		cursor = nil
	}
	writer.Close()
	sort.Strings(entries)
	start := sort.SearchStrings(entries, string(cursor))
	if start < len(entries) && entries[start] == string(cursor) {
		start++
	}
	entries = append(entries[start:], entries[:start]...)
	n := 0
	for i, name := range entries {
		if i >= limit {
			break
		}
		if err := ctx.Err(); err != nil {
			return n, errors.Join(result, err)
		}
		writer, err := acquire(ctx, root, "writer.lock", true)
		if err != nil {
			return n, errors.Join(result, err)
		}
		data, err := readPrivate(filepath.Join(root, name), MaxRecordBytes)
		if err == nil {
			// Cursor damage must not stop unrelated replay. Report failed cursor
			// persistence while still delivering this valid record.
			if cursorErr := publish(root, "cursor", []byte(name)); cursorErr != nil {
				result = errors.Join(result, cursorErr)
			}
		}
		writer.Close()
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		var r Record
		if err := decode(data, name, &r); err != nil {
			result = errors.Join(result, err)
			continue
		}
		if err := deliver(ctx, r); err != nil {
			result = errors.Join(result, err)
			continue
		}
		writer, err = acquire(ctx, root, "writer.lock", true)
		if err != nil {
			return n, errors.Join(result, err)
		}
		// Only remove the exact pending payload that was acknowledged.
		current, err := readPrivate(filepath.Join(root, name), MaxRecordBytes)
		if err == nil && !bytes.Equal(current, data) {
			err = ErrConflict
		}
		if err == nil {
			err = os.Remove(filepath.Join(root, name))
		}
		if err == nil {
			err = syncDir(root)
		}
		writer.Close()
		if err != nil {
			result = errors.Join(result, err)
		} else {
			n++
		}
	}
	return n, result
}

func decode(data []byte, name string, r *Record) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(r) != nil {
		return ErrCorrupt
	}
	if d.Decode(new(any)) != io.EOF {
		return ErrCorrupt
	}
	normal, err := normalize(*r)
	if err != nil || r.EventID+".json" != name {
		return ErrCorrupt
	}
	canonical, _ := json.Marshal(normal)
	if !bytes.Equal(data, canonical) {
		return ErrCorrupt
	}
	return nil
}

// scan has a fixed work bound. Invalid regular event files and interrupted
// writes are discarded under the writer lock; unsafe files are never followed.
func scan(root string, validate bool) ([]string, error) {
	f, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(MaxRecords + 8)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(entries) >= MaxRecords+8 {
		return nil, ErrFull
	}
	var names []string
	var result error
	for _, entry := range entries {
		name := entry.Name()
		if name == "writer.lock" || name == "drain.lock" || name == "cursor" {
			continue
		}
		path := filepath.Join(root, name)
		if name == "pending.tmp" {
			// The writer lock proves no publisher is active. Unlink rather than
			// follow this name, including an injected symlink.
			if err := os.Remove(path); err != nil {
				result = errors.Join(result, err)
			}
			result = errors.Join(result, ErrCorrupt)
			continue
		}
		if !validate && len(name) == 69 && hex64.MatchString(name[:64]) && name[64:] == ".json" {
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || checkPrivate(path, info) != nil {
				result = errors.Join(result, ErrCorrupt)
				continue
			}
			names = append(names, name)
			continue
		}
		data, err := readPrivate(path, MaxRecordBytes)
		if err != nil {
			if errors.Is(err, ErrCorrupt) {
				if err := os.Remove(path); err != nil {
					result = errors.Join(result, err)
				}
			}
			result = errors.Join(result, ErrCorrupt)
			continue
		}
		var r Record
		if decode(data, name, &r) != nil {
			if err := os.Remove(path); err != nil {
				result = errors.Join(result, err)
			}
			result = errors.Join(result, ErrCorrupt)
			continue
		}
		names = append(names, name)
	}
	return names, result
}

func prepare(ctx context.Context, dir string, create bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !filepath.IsAbs(dir) || len(dir) > 4096 {
		return "", ErrInvalid
	}
	if create {
		var missing []string
		for p := filepath.Clean(dir); ; p = filepath.Dir(p) {
			if _, err := os.Lstat(p); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			missing = append(missing, p)
			if filepath.Dir(p) == p {
				return "", ErrInvalid
			}
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		for _, p := range missing {
			if err := syncDir(filepath.Dir(p)); err != nil {
				return "", err
			}
		}
	}
	if err := privateDir(dir); err != nil {
		return "", err
	}
	root := filepath.Join(dir, spoolName)
	if create {
		if err := os.Mkdir(root, 0o700); err == nil {
			if err := syncDir(dir); err != nil {
				return "", err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	if err := privateDir(root); err != nil {
		return "", err
	}
	return root, nil
}

func privateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalid
	}
	return checkPrivate(path, info)
}

func openPrivate(path string, flags int) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, ErrInvalid
		}
		if err := checkPrivate(path, info); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := openFile(path, flags)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = ErrInvalid
	}
	if err == nil {
		err = checkPrivate(path, info)
	}
	current, statErr := os.Lstat(path)
	if err == nil && (statErr != nil || !os.SameFile(info, current) || !current.Mode().IsRegular()) {
		err = ErrInvalid
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func readPrivate(path string, max int64) ([]byte, error) {
	f, err := openPrivate(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(data)) > max {
		err = ErrCorrupt
	}
	return data, err
}

func publish(root, name string, data []byte) error {
	tmp := filepath.Join(root, "pending.tmp")
	f, err := openPrivate(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(root, name))
	}
	if err == nil {
		err = syncDir(root)
	}
	return err
}

func acquire(ctx context.Context, root, name string, wait bool) (*os.File, error) {
	f, err := openPrivate(filepath.Join(root, name), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	deadline := time.NewTimer(lockWait)
	defer deadline.Stop()
	for {
		if err := ctx.Err(); err != nil {
			f.Close()
			return nil, err
		}
		ok, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		if ok {
			return f, nil
		}
		if !wait {
			f.Close()
			return nil, ErrBusy
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-deadline.C:
			f.Close()
			return nil, ErrBusy
		case <-time.After(2 * time.Millisecond):
		}
	}
}
