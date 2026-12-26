package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestQueryUsesFreshLocalSymbolsWithExternalImports(t *testing.T) {
	for _, tc := range []struct {
		name, source, changed string
		line                  int
	}{
		{"main.go", "package main\nimport \"fmt\"\nfunc Refresh() {fmt.Println()}\n", "package main\nfunc Different(){}\n", 3},
		{"main.py", "import sys\ndef Refresh():\n    return sys.version\n", "def Different(): pass\n", 2},
		{"main.tsx", "import React from 'react';\nexport function Refresh(){ return <div/>; }", "export function Different(){}", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "main.tsx" && (os.Getenv("WITHERDB_CODEINDEX_TYPESCRIPT") == "" || os.Getenv("WITHERDB_CODEINDEX_NODE") == "") {
				t.Skip("configure the TypeScript compiler and Node")
			}
			if tc.name == "main.py" && os.Getenv("WITHERDB_CODEINDEX_PYTHON") == "" {
				if _, err := os.Stat("/usr/bin/python3"); err != nil {
					t.Skip("no system Python")
				}
			}
			ctx, s, p := fixture(t)
			write := func(data string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(p.Root, tc.name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			call := func(op string, q Request) any {
				t.Helper()
				v, err := s.Call(ctx, p, op, q)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			write(tc.source)
			call("index", Request{})
			call("fork", Request{Name: "trial"})
			p.Branch = "trial"
			for _, sym := range []string{"Refresh", "Other"} {
				call("put", Request{Key: sym, Text: "session expiry", Symbols: []string{tc.name + ":" + sym}})
			}
			query := func() Results {
				return call("query", Request{Files: []string{tc.name}, Line: tc.line, Query: "expiry"}).(Results)
			}
			got := query()
			if !got.Partial || got.Scope != "partial AST" || len(got.Matches) != 1 || got.Matches[0].Key != "Refresh" {
				t.Fatal(got)
			}
			write(tc.changed)
			if stale := query(); !stale.Partial || len(stale.Matches) > 0 {
				t.Fatal("stale symbol", stale)
			}
		})
	}
}
