package piscope

import (
	"context"
	"encoding/json"
	"hash"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const tsGap = `(?:[\s\p{Z}\x{000b}\x{feff}]|/\*[\s\S]*?\*/|//[^\r\n\x{2028}\x{2029}]*(?:\r\n|[\r\n\x{2028}\x{2029}]|$))*`

const tsQuotedModule = `(?:"(?:\\[\s\S]|[^"\\\r\n])*"|'(?:\\[\s\S]|[^'\\\r\n])*')`

var tsModuleLiteral = regexp.MustCompile(`(?s)^(?:\bfrom` + tsGap + `|\bimport` + tsGap + `\(` + tsGap + `|\bimport` + tsGap + `|\brequire` + tsGap + `\(` + tsGap + `)(` + tsQuotedModule + `)`)
var tsTemplateModule = regexp.MustCompile(`(?s)^\bimport` + tsGap + `\(` + tsGap + "(`[^`]*`)")

var tsLibraryPragma = regexp.MustCompile(`^<reference\s+(?:no-default-lib=["']true["']|lib=["'][a-zA-Z0-9.]+["'])\s*/?>`)

var tsPathPragma = regexp.MustCompile(`^<reference\s+path="([a-zA-Z0-9._/-]+)"\s*/>`)
var tsTypesPragma = regexp.MustCompile(`^<reference\s+types="([a-zA-Z0-9_/-]+)"(?:\s+resolution-mode="(?:require|import)")?\s*/>`)
var tsHTTPSImport = regexp.MustCompile(`^https://[a-zA-Z0-9.-]+/[a-zA-Z0-9_@./-]+$`)

func localTSPragma(name, value string, files map[string]string) bool {
	if tsLibraryPragma.MatchString(value) {
		return true
	}
	if !strings.HasPrefix(name, "node_modules/") || !strings.HasSuffix(name, ".d.ts") {
		return false
	}
	if types := tsTypesPragma.FindStringSubmatch(value); types != nil {
		if !modulePath(types[1]) {
			return false
		}
		base := "node_modules/@types/" + types[1]
		_, index := files[base+"/index.d.ts"]
		_, declaration := files[base+".d.ts"]
		return index || declaration
	}
	m := tsPathPragma.FindStringSubmatch(value)
	if m == nil || !strings.HasSuffix(m[1], ".d.ts") || !localReference(name, m[1]) {
		return false
	}
	_, ok := files[path.Join(path.Dir(name), m[1])]
	return ok
}

// Scan for literal prefixes before applying anchored checks. Running an
// unanchored regexp over every byte of lib.dom.d.ts can exhaust the hook budget.
func checkTSImports(ctx context.Context, name, source string, files map[string]string) error {
	count := 0
	// Reference paths are case-sensitive, even though pragma names are not.
	if strings.Contains(source, "///") || strings.Contains(source, "@") {
		if strings.Contains(strings.ToLower(source), "@jsximportsource") {
			return ErrUnknown
		}
		remaining := source
		for {
			_, tail, found := strings.Cut(remaining, "///")
			if !found {
				break
			}
			remaining = tail
			value := strings.TrimLeftFunc(tail, unicode.IsSpace)
			if len(value) >= len("<reference") && strings.EqualFold(value[:len("<reference")], "<reference") && !localTSPragma(name, value, files) {
				return ErrUnknown
			}
		}
	}
	for _, keyword := range []string{"from", "import", "require"} {
		remaining := source
		for {
			at := strings.Index(remaining, keyword)
			if at < 0 {
				break
			}
			count++
			if count > 4096 {
				return ErrBudget
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			matchSource := remaining[at:]
			remaining = matchSource[len(keyword):]
			match := tsModuleLiteral.FindStringSubmatch(matchSource)
			if match == nil {
				match = tsTemplateModule.FindStringSubmatch(matchSource)
			}
			if match == nil {
				continue
			}
			value := match[1][1 : len(match[1])-1]
			// Plain tsc does not fetch HTTPS specifiers in bundled Deno sources.
			// Their bytes and all local substitutions still enter the worktree digest.
			if strings.HasPrefix(name, "node_modules/") && strings.Contains(name, "/deno/") && tsHTTPSImport.MatchString(value) && !strings.Contains(value, "..") && !strings.Contains(value, "/.git/") {
				continue
			}
			if strings.HasPrefix(value, "node:") && modulePath(strings.TrimPrefix(value, "node:")) {
				continue
			}
			if strings.ContainsAny(value, "\\:\x00") || strings.HasPrefix(value, "/") || strings.HasPrefix(value, ".") && !localReference(name, value) {
				return ErrUnknown
			}
			if !strings.HasPrefix(value, ".") && !jsonPathsDescendant(value) {
				return ErrUnknown
			}
		}
	}
	return nil
}

func typeScriptSource(name string) bool {
	return strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".tsx") || strings.HasSuffix(name, ".mts") || strings.HasSuffix(name, ".cts")
}

func typeScriptProject(ctx context.Context, root, dir string, files map[string]string, plan Plan) error {
	// Automatic @types lookup and NodeNext package boundaries walk ancestors.
	// Refuse a scope with inputs above the project instead of traversing them.
	if !noAncestor(root, "node_modules", "package.json", "tsconfig.json") {
		return ErrUnknown
	}
	project := ""
	filesMode := false
	for i := 1; i < len(plan.argv); i++ {
		a := plan.argv[i]
		if a == "-p" || a == "--project" {
			project = path.Join(filepath.ToSlash(dir), plan.argv[i+1])
			i++
			continue
		}
		if typeScriptSource(a) {
			filesMode = true
		}
	}
	if !filesMode {
		if project == "" {
			var ok bool
			project, ok = nearest(files, dir, "tsconfig.json")
			if !ok {
				return ErrUnknown
			}
		} else if !strings.HasSuffix(project, ".json") {
			project = path.Join(project, "tsconfig.json")
		}
		if !validateTSConfig(project, files, make(map[string]bool), 0) {
			return ErrUnknown
		}
	}
	for name, source := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if typeScriptSource(name) {
			if !utf8.ValidString(source) || len(source) > 4<<20 {
				return ErrUnknown
			}
			if err := checkTSImports(ctx, name, source, files); err != nil {
				return err
			}
		}
		if path.Base(name) == "package.json" {
			if len(source) > 1<<20 {
				return ErrBudget
			}
			var pkg map[string]any
			if json.Unmarshal([]byte(source), &pkg) != nil {
				return ErrUnknown
			}
			for _, field := range []string{"types", "typings", "main", "exports", "imports", "typesVersions", "tsconfig"} {
				if field == "main" && pkg[field] == "" {
					continue
				}
				if !jsonPathsLocal(name, pkg[field]) {
					return ErrUnknown
				}
			}
			if !jsonPathsDescendant(pkg["imports"]) {
				return ErrUnknown
			}
		}
	}
	return nil
}

func jsonPathsLocal(name string, value any) bool {
	switch v := value.(type) {
	case nil, bool, float64:
		return true
	case string:
		return localReference(name, v)
	case []any:
		for _, item := range v {
			if !jsonPathsLocal(name, item) {
				return false
			}
		}
		return true
	case map[string]any:
		for _, item := range v {
			if !jsonPathsLocal(name, item) {
				return false
			}
		}
		return true
	}
	return false
}

func validateTSConfig(name string, files map[string]string, seen map[string]bool, depth int) bool {
	if seen[name] || depth > 16 || len(seen) >= 128 {
		return false
	}
	seen[name] = true
	source, ok := files[name]
	if !ok {
		return false
	}
	if len(source) > 1<<20 {
		return false
	}
	data, ok := jsonc(source)
	if !ok {
		return false
	}
	var config map[string]any
	if json.Unmarshal(data, &config) != nil {
		return false
	}
	for _, key := range []string{"files", "include", "exclude"} {
		if !jsonPathsLocal(name, config[key]) {
			return false
		}
	}
	if refs, ok := config["references"].([]any); ok {
		for _, ref := range refs {
			m, ok := ref.(map[string]any)
			if !ok {
				return false
			}
			p, ok := m["path"].(string)
			if !ok || !localReference(name, p) {
				return false
			}
			p = path.Join(path.Dir(name), p)
			if !strings.HasSuffix(p, ".json") {
				p = path.Join(p, "tsconfig.json")
			}
			if !validateTSConfig(p, files, seen, depth+1) {
				return false
			}
		}
	}
	if options, ok := config["compilerOptions"].(map[string]any); ok {
		// Checking JavaScript can introduce arbitrary JS module resolution.
		// These plans cover TypeScript/TSX; JS-checking configurations warn.
		if options["allowJs"] == true || options["checkJs"] == true {
			return false
		}
		if _, ok := options["plugins"]; ok {
			return false
		}
		for _, field := range []string{"types", "lib", "jsxImportSource"} {
			if !jsonPathsLocal(name, options[field]) || !jsonPathsDescendant(options[field]) {
				return false
			}
		}
		if suffixes, ok := options["moduleSuffixes"].([]any); ok {
			for _, value := range suffixes {
				suffix, ok := value.(string)
				if !ok || strings.ContainsAny(suffix, "/\\:\x00") {
					return false
				}
			}
		}
		for _, field := range []string{"baseUrl", "rootDir", "rootDirs", "typeRoots", "outDir", "declarationDir", "outFile", "tsBuildInfoFile", "mapRoot", "sourceRoot"} {
			if !jsonPathsLocal(name, options[field]) {
				return false
			}
		}
		// paths entries resolve against baseUrl rather than the config's dir.
		from := name
		if base, ok := options["baseUrl"].(string); ok {
			from = path.Join(path.Dir(name), base, "tsconfig.json")
		}
		if !jsonPathsLocal(from, options["paths"]) || !jsonPathsDescendant(options["paths"]) {
			return false
		}
	}
	if extends, ok := config["extends"]; ok {
		list := []any{extends}
		if a, ok := extends.([]any); ok {
			list = a
		}
		for _, item := range list {
			value, ok := item.(string)
			if !ok || !localReference(name, value) {
				return false
			}
			if !strings.HasPrefix(value, ".") && !jsonPathsDescendant(value) {
				return false
			}
			var next string
			if strings.HasPrefix(value, ".") {
				next = path.Join(path.Dir(name), value)
				if !strings.HasSuffix(next, ".json") {
					next += ".json"
				}
			} else {
				for parent := path.Dir(name); ; parent = path.Dir(parent) {
					parts := strings.Split(value, "/")
					packageName := parts[0]
					if strings.HasPrefix(packageName, "@") {
						if len(parts) < 2 {
							return false
						}
						packageName = path.Join(parts[0], parts[1])
					}
					if manifest, ok := files[path.Join(parent, "node_modules", packageName, "package.json")]; ok {
						var pkg map[string]any
						if json.Unmarshal([]byte(manifest), &pkg) != nil {
							return false
						}
						// Conditional exports and tsconfig redirections need the full
						// config resolver; never guess a fallback configuration.
						if pkg["exports"] != nil || pkg["tsconfig"] != nil {
							return false
						}
					}
					candidate := path.Join(parent, "node_modules", value)
					if _, ok := files[candidate]; ok {
						next = candidate
						break
					}
					if _, ok := files[candidate+".json"]; ok {
						next = candidate + ".json"
						break
					}
					if _, ok := files[path.Join(candidate, "tsconfig.json")]; ok {
						next = path.Join(candidate, "tsconfig.json")
						break
					}
					if parent == "." {
						break
					}
				}
			}
			if next == "" || !validateTSConfig(next, files, seen, depth+1) {
				return false
			}
		}
	}
	return true
}

// An inherited baseUrl can originate in a different config directory. Mapping
// values with parent traversals need full TypeScript option merging; refuse them
// rather than validating against the wrong base directory.
func jsonPathsDescendant(value any) bool {
	switch v := value.(type) {
	case string:
		for _, part := range strings.Split(v, "/") {
			if part == ".." {
				return false
			}
		}
		return true
	case []any:
		for _, item := range v {
			if !jsonPathsDescendant(item) {
				return false
			}
		}
	case map[string]any:
		for _, item := range v {
			if !jsonPathsDescendant(item) {
				return false
			}
		}
	}
	return true
}

// Remove only JSON comments and trailing commas, preserving strings. No code,
// JavaScript config, JSON5 expression or project parser is evaluated.
func jsonc(source string) ([]byte, bool) {
	if !utf8.ValidString(source) {
		return nil, false
	}
	b := []byte(source)
	quoted, escaped := false, false
	for i := 0; i < len(b); i++ {
		if quoted {
			if escaped {
				escaped = false
			} else if b[i] == '\\' {
				escaped = true
			} else if b[i] == '"' {
				quoted = false
			}
			continue
		}
		if b[i] == '"' {
			quoted = true
			continue
		}
		if b[i] != '/' || i+1 == len(b) {
			continue
		}
		if b[i+1] == '/' {
			for ; i < len(b) && b[i] != '\n' && b[i] != '\r'; i++ {
				if b[i] == 0xe2 && i+2 < len(b) && b[i+1] == 0x80 && (b[i+2] == 0xa8 || b[i+2] == 0xa9) {
					b[i], b[i+1], b[i+2] = ' ', ' ', ' '
					i += 2
					break
				}
				b[i] = ' '
			}
			continue
		}
		if b[i+1] == '*' {
			b[i], b[i+1] = ' ', ' '
			i += 2
			for ; i+1 < len(b) && !(b[i] == '*' && b[i+1] == '/'); i++ {
				if b[i] != '\n' {
					b[i] = ' '
				}
			}
			if i+1 >= len(b) {
				return nil, false
			}
			b[i], b[i+1] = ' ', ' '
			i++
		}
	}
	if quoted {
		return nil, false
	}
	quoted, escaped = false, false
	for i := 0; i < len(b); i++ {
		if quoted {
			if escaped {
				escaped = false
			} else if b[i] == '\\' {
				escaped = true
			} else if b[i] == '"' {
				quoted = false
			}
			continue
		}
		if b[i] == '"' {
			quoted = true
			continue
		}
		if b[i] == ',' {
			j := i + 1
			for j < len(b) && strings.ContainsRune(" \r\n\t", rune(b[j])) {
				j++
			}
			if j < len(b) && (b[j] == '}' || b[j] == ']') {
				b[i] = ' '
			}
		}
	}
	return b, true
}

func typeScriptEnvironment(ctx context.Context, h hash.Hash, root, dir, executable string) bool {
	if os.Getenv("NODE_OPTIONS") != "" || os.Getenv("NODE_PATH") != "" {
		return false
	}
	physical, err := filepath.EvalSymlinks(executable)
	if err != nil || filepath.Base(physical) != "tsc" || filepath.Base(filepath.Dir(physical)) != "bin" {
		return false
	}
	compiler := filepath.Dir(filepath.Dir(physical))
	manifest, err := smallFile(filepath.Join(compiler, "package.json"))
	if err != nil {
		return false
	}
	var pkg struct {
		Name string            `json:"name"`
		Bin  map[string]string `json:"bin"`
	}
	if json.Unmarshal(manifest, &pkg) != nil || pkg.Name != "typescript" || pkg.Bin["tsc"] != "./bin/tsc" && pkg.Bin["tsc"] != "bin/tsc" {
		return false
	}
	script, err := smallFile(physical)
	if err != nil || !tscLauncher.Match(script) {
		return false
	}
	node, ok := resolveExecutable(root, dir, "node")
	return ok && envFile(ctx, h, node, true) && envFile(ctx, h, executable, false) && envTree(ctx, h, compiler, nil, nil, nil)
}

var tscLauncher = regexp.MustCompile(`^#!/usr/bin/env node\r?\n\s*require\(['"]\.\./lib/tsc\.js['"]\);?\s*$`)
