package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

var ErrBlocked = errors.New("action blocked by witherDB")

type ExitError struct {
	Code int
}

func (e *ExitError) Error() string { return fmt.Sprintf("command exited with status %d", e.Code) }

type command struct {
	name        string
	operation   string
	syntax      string
	positionals []string
	flags       []string
	required    []string
}

var commands = []command{
	{"session list", "sessions", "session list [--limit N]", nil, []string{"limit"}, nil},
	{"override", "override", "override RECEIPT_ID --override-reason REASON", []string{"receipt_id"}, []string{"override-reason"}, []string{"override_reason"}},
	{"branch list", "branches", "branch list", nil, nil, nil},
	{"branch fork", "fork", "branch fork NAME [--workflow W]", []string{"name"}, []string{"workflow"}, nil},
	{"branch merge", "merge", "branch merge NAME", []string{"name"}, nil, nil},
	{"branch drop", "drop", "branch drop NAME", []string{"name"}, nil, nil},
	{"branch diff", "diff", "branch diff NAME", []string{"name"}, nil, nil},
	{"memory put", "put", "memory put KEY TEXT [--kind EPISODE|INVARIANT|SYMBOL_FACT] [--file PATH ...] [--symbol SYMBOL ...]", []string{"key", "text"}, []string{"kind", "file", "symbol"}, nil},
	{"memory verify", "verify", "memory verify KEY", []string{"key"}, nil, nil},
	{"memory list", "list", "memory list", nil, nil, nil},
	{"query", "query", "query QUERY [--file PATH ...] [--symbol SYMBOL ...] [--line N] [--column N] [--limit N] [--as-of N]", []string{"query"}, []string{"file", "symbol", "line", "column", "limit", "as-of"}, nil},
	{"check", "check_action", "check ACTION [--file PATH ...] [--override-reason REASON] [--kind CMD|EDIT|MIGRATION|DEPLOY]", []string{"action"}, []string{"file", "override-reason", "kind"}, nil},
	{"record", "record", "record ACTION --exit-code N [--file PATH ...] [--evidence TEXT] [--event-id ID] [--kind CMD|EDIT|MIGRATION|DEPLOY] [--tool test|build|lint]", []string{"action"}, []string{"exit-code", "file", "evidence", "event-id", "kind", "tool"}, []string{"exit_code"}},
	{"reject", "reject", "reject ACTION --evidence TEXT [--file PATH ...] [--kind CMD|EDIT|MIGRATION|DEPLOY]", []string{"action"}, []string{"evidence", "file", "kind"}, []string{"evidence"}},
	{"feedback", "report_warn_outcome", "feedback RECEIPT_ID OUTCOME", []string{"receipt_id", "outcome"}, nil, nil},
	{"stats", "stats", "stats", nil, nil, nil},
	{"events", "events", "events [--limit N]", nil, []string{"limit"}, nil},
	{"receipts", "receipts", "receipts", nil, nil, nil},
	{"index sync", "index", "index sync", nil, nil, nil},
	{"index history", "index_history", "index history [--limit N]", nil, []string{"limit"}, nil},
	{"index scope", "scope", "index scope FILE [--line N] [--column N]", []string{"file"}, []string{"line", "column"}, nil},
	{"exec", "", "exec [--file PATH ...] [--tool test|build|lint] [--override-reason REASON] -- ARGV...", nil, []string{"file", "tool", "override-reason"}, nil},
}

func Usage() string {
	var b strings.Builder
	b.WriteString("Usage: witherdb [--branch BRANCH] COMMAND\n\n")
	for _, cmd := range commands {
		fmt.Fprintf(&b, "  %s\n", cmd.syntax)
	}
	b.WriteString("\nAliases: put, fork, drop, merge, list (memory list).\n")
	b.WriteString("--branch BRANCH is accepted before the command or among its flags.\n")
	b.WriteString("WITHERDB_BRANCH selects the default branch; otherwise main is used.\n")
	b.WriteString("The project is detected from the current directory. Operation results are JSON.\n")
	b.WriteString("Use COMMAND --help for command-specific help. exec preserves child output and status.\n")
	b.WriteString("\nOther commands provided by the application:\n")
	b.WriteString("  help, init, serve, daemon, mcp, integration, hook, doctor, migrate, project add, cleanup\n")
	return b.String()
}

func Run(ctx context.Context, args []string, in io.Reader, out io.Writer, call func(context.Context, string, json.RawMessage) (any, error)) error {
	branch := os.Getenv("WITHERDB_BRANCH")
	if branch == "" {
		branch = "main"
	}
	request := map[string]any{"branch": branch}
	seen := make(map[string]bool)
	for len(args) > 0 && (args[0] == "--branch" || strings.HasPrefix(args[0], "--branch=")) {
		name, value, rest, err := flagValue(args)
		if err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("duplicate --%s", name)
		}
		seen[name] = true
		request["branch"], args = value, rest
	}
	if len(args) == 0 || (len(args) == 1 && isHelp(args[0])) {
		_, err := io.WriteString(out, Usage())
		return err
	}
	name := args[0]
	args = args[1:]
	switch name {
	case "put", "fork", "drop", "merge", "list":
		if name == "put" || name == "list" {
			name = "memory " + name
		} else {
			name = "branch " + name
		}
	case "branch", "memory", "index", "session":
		if len(args) == 0 || (len(args) == 1 && isHelp(args[0])) {
			return groupHelp(out, name)
		}
		name += " " + args[0]
		args = args[1:]
	}
	for _, cmd := range commands {
		if cmd.name != name {
			continue
		}
		argv, help, err := parse(cmd, args, request, seen)
		if help {
			_, err := io.WriteString(out, commandHelp(cmd))
			return err
		}
		if err != nil {
			return fmt.Errorf("%w\n%s", err, commandHelp(cmd))
		}
		if cmd.name == "exec" {
			return execute(ctx, argv, in, out, request, call)
		}
		if cmd.operation == "verify" {
			request["verified"] = true
		}
		if cmd.operation == "reject" {
			return errors.New("reject requires trusted reviewer authorization")
		}
		if cmd.operation == "check_action" {
			response := check(ctx, request, call)
			err := json.NewEncoder(out).Encode(response)
			if response.Decision == "hard_block" {
				return errors.Join(ErrBlocked, err)
			}
			return err
		}
		if call == nil {
			return errors.New("witherDB operation caller is unavailable")
		}
		data, err := json.Marshal(request)
		if err != nil {
			return err
		}
		result, err := call(ctx, cmd.operation, data)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(result)
	}
	return fmt.Errorf("unknown command %q (use --help)", name)
}

func isHelp(s string) bool { return s == "--help" || s == "-h" }

func commandHelp(cmd command) string {
	return "Usage: witherdb [--branch BRANCH] " + cmd.syntax + "\n\n--branch overrides WITHERDB_BRANCH (default main). Repeat --file/--symbol in order.\n"
}

func groupHelp(out io.Writer, group string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Usage: witherdb [--branch BRANCH] %s COMMAND\n\n", group)
	for _, cmd := range commands {
		if strings.HasPrefix(cmd.name, group+" ") {
			fmt.Fprintf(&b, "  %s\n", cmd.syntax)
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func parse(cmd command, args []string, request map[string]any, seen map[string]bool) ([]string, bool, error) {
	var positionals, argv []string
	terminated := false
	for len(args) > 0 {
		a := args[0]
		if a == "--" {
			terminated = true
			if cmd.name == "exec" {
				argv = args[1:]
			} else {
				positionals = append(positionals, args[1:]...)
			}
			break
		}
		if a == "--help" || a == "-h" {
			return nil, true, nil
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			positionals = append(positionals, a)
			args = args[1:]
			continue
		}
		flagName, _, _ := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		allowed := flagName == "branch"
		for _, name := range cmd.flags {
			allowed = allowed || flagName == name
		}
		if !strings.HasPrefix(a, "--") || !allowed {
			return nil, false, fmt.Errorf("unknown flag %q", a)
		}
		name, value, rest, err := flagValue(args)
		if err != nil {
			return nil, false, err
		}
		args = rest
		if seen[name] && name != "file" && name != "symbol" {
			return nil, false, fmt.Errorf("duplicate --%s", name)
		}
		seen[name] = true
		key := strings.ReplaceAll(name, "-", "_")
		switch name {
		case "file", "symbol":
			key = "files"
			if name == "symbol" {
				key = "symbols"
			}
			items, _ := request[key].([]string)
			request[key] = append(items, value)
		case "line", "column", "limit", "as-of", "exit-code":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 || ((name == "line" || name == "column" || name == "limit") && n == 0) || (name == "exit-code" && n > 255) {
				return nil, false, fmt.Errorf("invalid --%s: expected %s", name, integerRange(name))
			}
			request[key] = n
		default:
			request[key] = value
		}
	}
	if len(positionals) != len(cmd.positionals) {
		return nil, false, fmt.Errorf("expected %d positional arguments, got %d", len(cmd.positionals), len(positionals))
	}
	for i, key := range cmd.positionals {
		if key == "file" {
			request["files"] = []string{positionals[i]}
		} else {
			request[key] = positionals[i]
		}
	}
	for _, key := range cmd.required {
		if _, ok := request[key]; !ok {
			return nil, false, fmt.Errorf("missing --%s", strings.ReplaceAll(key, "_", "-"))
		}
	}
	for key, value := range request {
		switch v := value.(type) {
		case string:
			if err := validString(key, v); err != nil {
				return nil, false, err
			}
		case []string:
			for _, s := range v {
				if err := validString(key, s); err != nil {
					return nil, false, err
				}
			}
		}
	}
	if kind, ok := request["kind"].(string); ok {
		allowed := []string{"CMD", "EDIT", "MIGRATION", "DEPLOY"}
		if cmd.operation == "put" {
			allowed = []string{"EPISODE", "INVARIANT", "SYMBOL_FACT"}
		}
		if !contains(allowed, kind) {
			return nil, false, fmt.Errorf("invalid --kind (expected %s)", strings.Join(allowed, "|"))
		}
	}
	if tool, ok := request["tool"].(string); ok && !contains([]string{"test", "build", "lint"}, tool) {
		return nil, false, errors.New("invalid --tool (expected test|build|lint)")
	}
	if _, ok := request["column"]; ok {
		if _, ok := request["line"]; !ok {
			return nil, false, errors.New("--column requires --line")
		}
	}
	if cmd.name == "exec" {
		if !terminated || len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
			return nil, false, errors.New("exec requires -- followed by an executable and its arguments")
		}
		for _, arg := range argv {
			if !utf8.ValidString(arg) || strings.ContainsRune(arg, '\x00') {
				return nil, false, errors.New("exec arguments must be valid UTF-8 without NUL bytes")
			}
		}
	}
	return argv, false, nil
}

func flagValue(args []string) (string, string, []string, error) {
	name, value, hasValue := strings.Cut(strings.TrimPrefix(args[0], "--"), "=")
	if hasValue {
		return name, value, args[1:], nil
	}
	if len(args) < 2 || strings.HasPrefix(args[1], "--") || args[1] == "-h" {
		return "", "", nil, fmt.Errorf("--%s requires a value (use --%s=VALUE for values beginning with --)", name, name)
	}
	return name, args[1], args[2:], nil
}

func validString(name, value string) error {
	if strings.TrimSpace(value) == "" || !utf8.ValidString(value) || strings.ContainsRune(value, '\x00') {
		return fmt.Errorf("%s must be nonblank UTF-8 without NUL bytes", name)
	}
	return nil
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func integerRange(name string) string {
	switch name {
	case "exit-code":
		return "an integer from 0 to 255"
	case "as-of":
		return "a nonnegative integer"
	default:
		return "a positive integer"
	}
}
