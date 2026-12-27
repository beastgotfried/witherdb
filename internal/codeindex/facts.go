package codeindex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strconv"
	"strings"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

const parserVersion = "syntax-v4"

// Position uses one-based lines and byte columns; Offset is a zero-based byte offset.
type Position struct {
	Line   int `json:"line"`
	Column int `json:"column"`
	Offset int `json:"offset"`
}

// Declaration has a half-open source range and a file-local name.
type Declaration struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Start    Position `json:"start"`
	End      Position `json:"end"`
	Exported bool     `json:"exported,omitempty"`
}

type facts struct {
	Package      string        `json:"package,omitempty"`
	Module       string        `json:"module,omitempty"`
	Declarations []Declaration `json:"declarations,omitempty"`
	Imports      []string      `json:"imports,omitempty"`
	Dependencies []dependency  `json:"dependencies,omitempty"`
	Exports      []string      `json:"exports,omitempty"`
	Signals      []string      `json:"signals,omitempty"`
	Partial      bool          `json:"partial"`
	// Unavailable facts are published as file-only fallbacks and retried on Sync.
	Unavailable bool `json:"unavailable,omitempty"`
}

type dependency struct {
	Module string   `json:"module"`
	Names  []string `json:"names,omitempty"`
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func language(name string) string {
	if path.Base(name) == "go.mod" {
		return "gomod"
	}
	switch path.Ext(name) {
	case ".go":
		return "go"
	case ".py", ".pyi":
		return "python"
	case ".ts", ".tsx":
		return "typescript"
	}
	return "text"
}

func extract(name string, data []byte) facts {
	f := facts{}
	switch language(name) {
	case "gomod":
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(strings.SplitN(line, "//", 2)[0])
			if len(fields) == 2 && fields[0] == "module" {
				module := strings.Trim(fields[1], "\"")
				if privacy.Mask(module) == module {
					f.Module = module
				}
				break
			}
		}
		f.Partial = f.Module == ""
		return f
	case "text":
		f.Partial = true
		return f
	case "python", "typescript":
		// Sync uses the batched parser path; extract remains useful for small callers.
		p := newParsers()
		return p.extractOne(name, data)
	}
	fs := token.NewFileSet()
	tree, err := parser.ParseFile(fs, name, data, parser.AllErrors|parser.SkipObjectResolution)
	f.Partial = err != nil
	if tree == nil {
		return f
	}
	f.Package = tree.Name.Name
	pos := func(p token.Pos) Position {
		v := fs.PositionFor(p, false)
		return Position{Line: v.Line, Column: v.Column, Offset: v.Offset}
	}
	add := func(name, kind string, n ast.Node) {
		if len(f.Declarations) >= 10000 {
			f.Partial = true
			return
		}
		exported := ast.IsExported(name[strings.LastIndex(name, ".")+1:])
		f.Declarations = append(f.Declarations, Declaration{Name: name, Kind: kind, Start: pos(n.Pos()), End: pos(n.End()), Exported: exported})
		if exported {
			f.Exports = append(f.Exports, name)
		}
	}
	for _, declaration := range tree.Decls {
		switch d := declaration.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) == 1 {
				receiver := receiverName(d.Recv.List[0].Type)
				if receiver == "" {
					f.Partial = true
					continue
				}
				name = receiver + "." + name
			}
			add(name, "func", d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				var rangeNode ast.Node = spec
				if len(d.Specs) == 1 && !d.Lparen.IsValid() {
					rangeNode = d
				}
				switch s := spec.(type) {
				case *ast.TypeSpec:
					add(s.Name.Name, "type", rangeNode)
				case *ast.ValueSpec:
					for _, name := range s.Names {
						add(name.Name, strings.ToLower(d.Tok.String()), rangeNode)
					}
				}
			}
		}
	}
	for i, imp := range tree.Imports {
		if i >= 128 {
			f.Partial = true
			break
		}
		value, err := strconv.Unquote(imp.Path.Value)
		if err != nil || strings.ContainsRune(value, 0) || privacy.Mask(value) != value {
			f.Partial = true
			continue
		}
		f.Imports = append(f.Imports, value)
	}
	return f
}

func receiverName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return receiverName(e.X)
	case *ast.IndexExpr:
		return receiverName(e.X)
	case *ast.IndexListExpr:
		return receiverName(e.X)
	}
	return ""
}

func generated(data []byte) bool {
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		trimmed := bytes.TrimLeft(line, " \t")
		if bytes.HasPrefix(trimmed, []byte("package")) && len(trimmed) > len("package") && (trimmed[len("package")] == ' ' || trimmed[len("package")] == '\t') {
			break
		}
		if bytes.HasPrefix(line, []byte("// Code generated ")) && bytes.HasSuffix(line, []byte(" DO NOT EDIT.")) {
			return true
		}
	}
	return false
}

func offset(data []byte, line, column int) (int, bool) {
	if line < 1 || column < 1 {
		return 0, false
	}
	start := 0
	for n := 1; n < line; n++ {
		next := bytes.IndexByte(data[start:], '\n')
		if next < 0 {
			return 0, false
		}
		start += next + 1
	}
	end := bytes.IndexByte(data[start:], '\n')
	if end < 0 {
		end = len(data) - start
	}
	if column-1 > end {
		return 0, false
	}
	return start + column - 1, true
}

func sourceOffset(data []byte, lang string, line, column int) (int, bool) {
	if lang == "go" {
		return offset(data, line, column)
	}
	if line < 1 || column < 1 {
		return 0, false
	}
	start, current := 0, 1
	for i := 0; i <= len(data); {
		width := 0
		if i < len(data) {
			switch data[i] {
			case '\n':
				width = 1
			case '\r':
				width = 1
				if i+1 < len(data) && data[i+1] == '\n' {
					width = 2
				}
			case 0xe2:
				if lang == "typescript" && i+2 < len(data) && data[i+1] == 0x80 && (data[i+2] == 0xa8 || data[i+2] == 0xa9) {
					width = 3
				}
			}
		}
		if width > 0 || i == len(data) {
			if current == line {
				if column-1 <= i-start {
					return start + column - 1, true
				}
				return 0, false
			}
			current++
			start = i + width
		}
		if i == len(data) {
			break
		}
		if width > 0 {
			i += width
		} else {
			i++
		}
	}
	return 0, false
}
