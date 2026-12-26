//go:build darwin || linux

package piscope

import (
	"context"
	"testing"
)

func TestTypeScriptBundledDeclarations(t *testing.T) {
	root := worktree(t)
	put(t, root, "tsconfig.json", `{"compilerOptions":{"moduleResolution":"bundler","skipLibCheck":true,"jsx":"react-jsx"}}`)
	put(t, root, "src/App.tsx", `import type { Ref } from "react"; const n: Ref = 1;`)
	put(t, root, "node_modules/@types/react/package.json", `{"main":"","types":"index.d.ts"}`)
	put(t, root, "node_modules/@types/react/index.d.ts", "/// <reference path=\"global.d.ts\" />\nexport type Ref=GlobalRef;")
	put(t, root, "node_modules/@types/react/global.d.ts", "type GlobalRef=string;")
	put(t, root, "node_modules/@types/react/next.d.ts", `/// <reference types="react/next" />`)
	put(t, root, "node_modules/tool/importMeta.d.ts", `/// <reference path="./otherFile.d.ts" />`)
	put(t, root, "node_modules/tool/otherFile.d.ts", "export type Info = number;")
	put(t, root, "node_modules/@types/node/index.d.ts", "declare const process: unknown;")
	put(t, root, "node_modules/tool/index.d.ts", `/// <reference types="node" resolution-mode="require"/>`)
	put(t, root, "node_modules/tool/deno/main.ts", `import {foo} from "https://example.org/std@0.1.0/module.ts";`)
	const action = "./node_modules/.bin/tsc --noEmit"
	before := compilerTake(t, root, action)
	put(t, root, "node_modules/@types/react/global.d.ts", "type GlobalRef=number;")
	if compilerTake(t, root, action) == before {
		t.Fatal("declaration repair did not change state")
	}
	for _, bad := range []string{
		`/// <reference path="../../../../outside.d.ts" />`,
		`/// <reference path="missing.d.ts" />`,
		`/// <reference types="node" path="../outside.d.ts" />`,
		`/// <reference types="missing" />`,
		`/// <reference types="/outside" />`,
		`/// <reference types="../outside" />`,
		`/// <reference path="./global.d.ts" preserve="true" />`,
		`import x from "https://example.org/../../escape.ts";`,
		`import x from "file:///outside.ts";`,
	} {
		put(t, root, "node_modules/@types/react/index.d.ts", bad)
		if _, err := ExecutionSnapshot(context.Background(), root, ".", Analyze(action)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestTypeScriptNoEmitFlags(t *testing.T) {
	for _, cmd := range []string{"./node_modules/.bin/tsc --noEmit --skipLibCheck src/lib/validation.ts", "tsc --noEmit --allowImportingTsExtensions"} {
		if !Analyze(cmd).Eligible {
			t.Errorf("missing support for %s", cmd)
		}
	}
	for _, cmd := range []string{"tsc --skipLibCheck", "tsc --noEmit --skipLibCheck --skipLibCheck", "tsc --noEmit --skipLibCheck --watch", "npm run build", "npx tsc --noEmit"} {
		if Analyze(cmd).Eligible {
			t.Errorf("unsafe command %s", cmd)
		}
	}
}
