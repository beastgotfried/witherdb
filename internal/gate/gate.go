package gate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/privacy"
)

const (
	Fresh    = "fresh"
	Drift    = "secondary_changed"
	Expired  = "expired"
	Unknown  = "unknown"
	MaxFiles = 32
)

var sensitive = regexp.MustCompile(`(?i)(authorization|bearer\s+|private[ _-]?key|password|passwd|secret|token\s*[:=]|api[ _-]?key|postgres(ql)?://|[a-z][a-z0-9+.-]*://[^/\s]+@|gh[pousr]_|github_pat_|sk-[a-zA-Z0-9_-]{10,}|AKIA[A-Z0-9]{16})`)
var noise = regexp.MustCompile(`(?i)([a-z]:)?[/\\][^\s:]+|:\d+(:\d+)?|\d{4}-\d{2}-\d{2}T[^\s]+`)

func Digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func Redact(s string, limit int) string {
	s = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), ""))
	if limit <= 0 {
		return ""
	}
	if sensitive.MatchString(s) {
		s = "[redacted]"
	} else {
		s = privacy.Mask(s)
	}
	if len(s) > limit {
		s = s[:limit]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

func ErrorSignature(s string) string {
	return Digest([]byte(strings.Join(strings.Fields(noise.ReplaceAllString(Redact(s, 512), " ")), " ")))
}

// Shell whitespace, quoting, and case can change the action. Never collapse them for an exact match.
func Fingerprint(kind, dir, action string) string {
	data, _ := json.Marshal([]string{kind, dir, action})
	return Digest(data)
}

func Relative(root, path string) (string, error) {
	if path == "" || len(path) > 4096 || strings.ContainsAny(path, "\x00\r\n") {
		return "", errors.New("invalid path")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	rel, err := filepath.Rel(root, filepath.Clean(path))
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("path outside worktree")
	}
	return filepath.ToSlash(rel), nil
}

func hashFile(ctx context.Context, root, path string) (string, error) {
	if !filepath.IsLocal(filepath.FromSlash(path)) {
		return "", errors.New("invalid dependency path")
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	p := filepath.Join(root, filepath.FromSlash(path))
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	if _, err := Relative(root, real); err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return "", errors.New("dependency must be a regular file of at most 16 MiB")
	}
	f, err := os.Open(real)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 32<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	after, err := os.Stat(p)
	if err != nil || !os.SameFile(info, after) || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return "", errors.New("dependency changed during hash check")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func Snapshot(ctx context.Context, root string, paths []string) (map[string]string, error) {
	if len(paths) > MaxFiles {
		return nil, errors.New("too many dependencies")
	}
	out := make(map[string]string, len(paths))
	for _, path := range paths {
		rel, err := Relative(root, path)
		if err != nil {
			return nil, err
		}
		if _, ok := out[rel]; ok {
			continue
		}
		h, err := hashFile(ctx, root, rel)
		if err != nil {
			return nil, errors.New("cannot establish dependency hash")
		}
		out[rel] = h
	}
	return out, nil
}

func Freshness(ctx context.Context, root, primary string, files map[string]string) string {
	if len(files) == 0 || len(files) > MaxFiles {
		return Unknown
	}
	if primary != "" && files[primary] == "" {
		return Unknown
	}
	state := Fresh
	for path, want := range files {
		actual, err := hashFile(ctx, root, path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && path == primary {
				return Expired
			}
			state = Unknown
			continue
		}
		if actual != want {
			if primary == "" || path == primary {
				return Expired
			}
			if state != Unknown {
				state = Drift
			}
		}
	}
	return state
}

type Receipt struct {
	ID       string            `json:"receipt_id"`
	Primary  string            `json:"primary"`
	Evidence string            `json:"evidence"`
	Files    map[string]string `json:"files"`
}

func Decide(ctx context.Context, root string, r Receipt, override string) hooks.Response {
	d := hooks.Response{Decision: hooks.Allow}
	if r.ID == "" {
		return d
	}
	d.Freshness = Freshness(ctx, root, r.Primary, r.Files)
	if d.Freshness == Expired {
		return d
	}
	d.ReceiptID = r.ID
	d.Evidence = r.Evidence
	if strings.TrimSpace(override) != "" {
		d.Reason = "one-time override"
		return d
	}
	if d.Freshness != Fresh || r.Primary == "" {
		d.Decision = hooks.SoftWarn
		d.Reason = "prior failure; dependencies changed or incomplete"
		return d
	}
	d.Decision = hooks.HardBlock
	d.Reason = "same failed action and unchanged dependencies; change the approach or supply an override reason"
	return d
}
