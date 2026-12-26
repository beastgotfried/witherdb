package piscope

import (
	"context"
	"path"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// These labels describe the entire shell action, never which step ran or failed.
// Only the original simple argv grammar can establish veto eligibility.
func operationalPlan(action string, p Plan) Plan {
	if len(action) > 16384 || strings.ContainsRune(action, 0) {
		return p
	}
	script, err := syntax.NewParser().Parse(strings.NewReader(action), "")
	if err != nil {
		return p
	}
	for _, stmt := range script.Stmts {
		classifyStep(&p, stmt, 0)
	}
	return p
}

func classifyStep(p *Plan, stmt *syntax.Stmt, depth int) {
	if depth > 16 || stmt.Background || stmt.Negated {
		return
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.BinaryCmd:
		classifyStep(p, cmd.X, depth+1)
		classifyStep(p, cmd.Y, depth+1)
	case *syntax.Subshell:
		for _, sub := range cmd.Stmts {
			classifyStep(p, sub, depth+1)
		}
	case *syntax.Block:
		for _, sub := range cmd.Stmts {
			classifyStep(p, sub, depth+1)
		}
	case *syntax.CallExpr:
		args := cmd.Args
		for len(args) > 0 {
			name := path.Base(args[0].Lit())
			args = args[1:]
			switch name {
			case "command", "exec":
				continue
			case "env":
				for len(args) > 0 && strings.Contains(args[0].Lit(), "=") {
					args = args[1:]
				}
				continue
			case "timeout":
				if len(args) < 2 || strings.HasPrefix(args[0].Lit(), "-") {
					return
				}
				args = args[1:]
				continue
			case "bash", "sh":
				if len(args) != 2 || (args[0].Lit() != "-c" && args[0].Lit() != "-lc") || len(args[1].Parts) != 1 || depth >= 4 {
					return
				}
				var script string
				switch q := args[1].Parts[0].(type) {
				case *syntax.SglQuoted:
					if !q.Dollar {
						script = q.Value
					}
				case *syntax.DblQuoted:
					if !q.Dollar {
						script = (&syntax.Word{Parts: q.Parts}).Lit()
					}
				}
				if nested, err := syntax.NewParser().Parse(strings.NewReader(script), ""); err == nil {
					for _, sub := range nested.Stmts {
						classifyStep(p, sub, depth+1)
					}
				}
				return
			case "npx":
				if len(args) > 0 && (args[0].Lit() == "--no-install" || args[0].Lit() == "--yes") {
					args = args[1:]
				}
				if len(args) == 0 {
					return
				}
				switch args[0].Lit() {
				case "tsc", "vitest", "vite", "eslint", "jest":
					continue
				}
				return
			}
			sub := ""
			if len(args) > 0 {
				sub = args[0].Lit()
			}
			switch name {
			case "npm", "pnpm", "yarn", "bun":
				if (sub == "run" || sub == "run-script") && len(args) > 1 {
					sub = args[1].Lit()
				}
				switch sub {
				case "test", "build", "lint", "submit":
					p.Tool, p.Summary = sub, "shell sequence with "+name+" "+sub
				case "typecheck", "type-check":
					p.Tool, p.Summary = "build", "shell sequence with type check"
				}
			case "go":
				switch sub {
				case "test", "build":
					p.Tool, p.Summary = sub, "shell sequence with go "+sub
				case "vet":
					p.Tool, p.Summary = "lint", "shell sequence with go vet"
				}
			case "gofmt":
				if sub == "-l" || sub == "-w" || sub == "-d" {
					p.Tool, p.Summary = "lint", "shell sequence with gofmt"
				}
			case "tsc":
				p.Tool, p.Summary = "build", "shell sequence with TypeScript"
			case "vite":
				if sub == "build" {
					p.Tool, p.Summary = "build", "shell sequence with Vite build"
				}
			case "jest", "vitest", "pytest":
				p.Tool, p.Summary = "test", "shell sequence with "+name
			case "eslint":
				p.Tool, p.Summary = "lint", "shell sequence with eslint"
			}
			return
		}
	}
}

// This bounded change detector is not a dependency closure. It can discard
// advice after an edit but must never contribute to a verdict fingerprint.
func AdvisorySnapshot(ctx context.Context, root, dir string) string {
	digest, err := captureSelected(ctx, root, dir, snapshotLimits, nil, nil, func(name string, directory bool) bool {
		return !directory || path.Base(name) != "node_modules"
	}, nil)
	if err != nil {
		return ""
	}
	return digest
}
