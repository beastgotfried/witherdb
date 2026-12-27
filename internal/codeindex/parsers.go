package codeindex

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

// These helpers parse supplied snapshots. Neither helper loads project modules,
// configuration, plugins or dependencies. In particular TypeScript uses only
// createSourceFile, not createProgram or a filesystem-backed compiler host.
//
//go:embed python.py
var pythonParser string

//go:embed typescript.cjs
var typescriptParser string

const maxParserBatchBytes = 8 << 20
const maxParserBatchFiles = 128

type parsers struct {
	python, node, compiler string
	pythonID, tsID         string
}

func trustedTool(value, root string, content bool) (string, string) {
	if !filepath.IsAbs(value) {
		return "", "unavailable"
	}
	full, err := filepath.EvalSymlinks(value)
	if err != nil {
		return "", "unavailable"
	}
	if root != "" {
		rel, err := filepath.Rel(root, full)
		if err != nil || rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", "unavailable"
		}
	}
	info, err := os.Stat(full)
	if err != nil || !info.Mode().IsRegular() {
		return "", "unavailable"
	}
	id := full + "\x00" + strconv.FormatInt(info.Size(), 10) + "\x00" + strconv.FormatInt(info.ModTime().UnixNano(), 10)
	if content {
		f, err := os.Open(full)
		if err != nil {
			return "", "unavailable"
		}
		data, err := io.ReadAll(io.LimitReader(f, 32<<20+1))
		f.Close()
		if err != nil || len(data) > 32<<20 {
			return "", "unavailable"
		}
		id += "\x00" + digest(data)
	}
	return full, digest([]byte(id))[:24]
}

func newParsers(roots ...string) *parsers {
	root := ""
	if len(roots) > 0 {
		root = roots[0]
		if canonical, err := canonicalRoot(root); err == nil {
			root = canonical
		}
	}
	p := &parsers{}
	python := os.Getenv("WITHERDB_CODEINDEX_PYTHON")
	if python == "" {
		python = "/usr/bin/python3"
	}
	p.python, p.pythonID = trustedTool(python, root, false)
	var nodeID string
	p.node, nodeID = trustedTool(os.Getenv("WITHERDB_CODEINDEX_NODE"), root, false)
	p.compiler, p.tsID = trustedTool(os.Getenv("WITHERDB_CODEINDEX_TYPESCRIPT"), root, true)
	if p.node == "" || p.compiler == "" {
		p.tsID = "unavailable"
	} else {
		p.tsID = digest([]byte(p.tsID + nodeID))[:24]
	}
	return p
}

func (p *parsers) version(name string) string {
	switch language(name) {
	case "python":
		return parserVersion + ":python:" + p.pythonID
	case "typescript":
		dialect := "ts"
		if strings.HasSuffix(name, ".tsx") {
			dialect = "tsx"
		}
		return parserVersion + ":calls-v1:" + dialect + ":" + p.tsID
	default:
		return parserVersion
	}
}

func (p *parsers) key(name, hash string) string {
	return language(name) + ":" + p.version(name) + ":" + hash
}

type parserInput struct {
	Key  string `json:"key"`
	Text string `json:"text"`
	TSX  bool   `json:"tsx,omitempty"`
}

func (p *parsers) extractOne(name string, data []byte) facts {
	parsed := p.batch(context.Background(), map[string]source{name: {hash: digest(data), data: data}})
	return parsed[p.key(name, digest(data))]
}

// batch starts at most one interpreter per bounded batch, rather than one per
// file. Hash keys are path independent; TS and TSX have distinct parser keys.
func (p *parsers) batch(ctx context.Context, sources map[string]source) map[string]facts {
	out := map[string]facts{}
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, lang := range []string{"python", "typescript"} {
		var inputs []parserInput
		size := 0
		flush := func() {
			if len(inputs) == 0 {
				return
			}
			for _, input := range inputs {
				out[input.Key] = facts{Partial: true, Unavailable: true}
			}
			if lang == "python" && p.python == "" || lang == "typescript" && p.tsID == "unavailable" {
				// Missing operator tools are stable fallbacks until configuration changes.
				for _, input := range inputs {
					out[input.Key] = facts{Partial: true}
				}
			} else {
				for key, f := range p.run(ctx, lang, inputs) {
					out[key] = f
				}
			}
			inputs, size = nil, 0
		}
		seen := map[string]bool{}
		for _, name := range names {
			if language(name) != lang {
				continue
			}
			src := sources[name]
			key := p.key(name, src.hash)
			if seen[key] {
				continue
			}
			seen[key] = true
			if !utf8.Valid(src.data) {
				out[key] = facts{Partial: true}
				continue
			}
			if len(inputs) >= maxParserBatchFiles || size+len(src.data) > maxParserBatchBytes {
				flush()
			}
			inputs = append(inputs, parserInput{Key: key, Text: string(src.data), TSX: strings.HasSuffix(name, ".tsx")})
			size += len(src.data)
		}
		flush()
	}
	return out
}

func (p *parsers) run(ctx context.Context, lang string, inputs []parserInput) map[string]facts {
	out := map[string]facts{}
	data, err := json.Marshal(inputs)
	if err != nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if lang == "python" {
		cmd = exec.CommandContext(ctx, p.python, "-I", "-S", "-B", "-c", pythonParser)
	} else {
		cmd = exec.CommandContext(ctx, p.node, "--no-addons", "--max-old-space-size=256", "-e", typescriptParser, p.compiler)
	}
	dir, err := os.MkdirTemp("", "witherdb-syntax-")
	if err != nil {
		return out
	}
	defer os.RemoveAll(dir)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "TMP=" + dir, "TEMP=" + dir}
	// Required for child process startup on Windows; no NODE_OPTIONS, PYTHONPATH,
	// user site packages or repository environment reaches the helper.
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		cmd.Env = append(cmd.Env, "SystemRoot="+systemRoot)
	}
	cmd.Stdin = bytes.NewReader(data)
	output := &boundedBuffer{remaining: 32 << 20}
	cmd.Stdout, cmd.Stderr = output, io.Discard
	if cmd.Run() != nil {
		return out
	}
	allowed := map[string]int{}
	for _, input := range inputs {
		allowed[input.Key] = len(input.Text)
	}
	scanner := bufio.NewScanner(bytes.NewReader(output.data))
	scanner.Buffer(make([]byte, 4096), 16<<20)
	for scanner.Scan() {
		var item struct {
			Key   string `json:"key"`
			Facts facts  `json:"facts"`
		}
		if json.Unmarshal(scanner.Bytes(), &item) != nil {
			return map[string]facts{}
		}
		size, ok := allowed[item.Key]
		if !ok {
			return map[string]facts{}
		}
		out[item.Key] = sanitizeFacts(item.Facts, size)
	}
	if scanner.Err() != nil {
		return map[string]facts{}
	}
	return out
}

func sanitizeFacts(f facts, size int) facts {
	decls := f.Declarations[:0]
	for i, d := range f.Declarations {
		if i >= 10000 || d.Name == "" || len(d.Name) > 4096 || strings.ContainsRune(d.Name, 0) || privacy.Mask(d.Name) != d.Name || d.Start.Offset < 0 || d.End.Offset > size || d.Start.Offset >= d.End.Offset || d.Start.Line < 1 || d.Start.Column < 1 || d.End.Line < d.Start.Line || d.End.Column < 1 {
			f.Partial = true
			continue
		}
		decls = append(decls, d)
	}
	f.Declarations = decls
	clean := func(values []string, limit int) []string {
		out := []string{}
		for i, value := range values {
			if i >= limit || value == "" || strings.ContainsRune(value, 0) || len(value) > 4096 || privacy.Mask(value) != value {
				f.Partial = true
				continue
			}
			out = append(out, value)
		}
		sort.Strings(out)
		return compact(out)
	}
	f.Imports = clean(f.Imports, 128)
	f.Exports = clean(f.Exports, 10000)
	signals := f.Signals[:0]
	for i, signal := range f.Signals {
		if i >= 13 || !approachSignal(signal) {
			f.Partial = true
			continue
		}
		signals = append(signals, signal)
	}
	sort.Strings(signals)
	f.Signals = compact(signals)
	deps := f.Dependencies[:0]
	for i, d := range f.Dependencies {
		if i >= 128 || len(clean([]string{d.Module}, 1)) == 0 {
			f.Partial = true
			continue
		}
		d.Names = clean(d.Names, 128)
		deps = append(deps, d)
	}
	f.Dependencies = deps
	return f
}
