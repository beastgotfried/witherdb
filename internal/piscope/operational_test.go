package piscope

import (
	"strings"
	"testing"
)

func TestOperationalPlans(t *testing.T) {
	for cmd, tool := range map[string]string{
		"cd /app && npm run submit":                           "submit",
		"npm run submit":                                      "submit",
		"CI=true npm test -- --run":                           "test",
		"env CI=true npm run build":                           "build",
		"gofmt -w server.go && go test -run TestX ./rest/...": "test",
		"go test -json ./... 2>&1 | tee /tmp/log":             "test",
		"npx --no-install tsc --noEmit":                       "build",
		"bash -lc 'cd /app && npm test && npm run build'":     "build",
		"cd /app\nnpm run build && npm run submit":            "submit",
		"./node_modules/.bin/vitest run":                      "test",
		"node_modules/.bin/tsc --project tsconfig.json":       "build",
		"echo 'npm test'":                                     "shell",
		"cat <<EOF\nnpm run build\nEOF":                       "shell",
		"echo $(npm test)":                                    "shell",
		"curl https://example.invalid":                        "shell",
		"cd x && echo private-data":                           "shell",
		"npm run private-script":                              "shell",
		"npm run build || true":                               "build",
	} {
		got := Analyze(cmd)
		if got.Tool != tool || got.Eligible || !strings.HasPrefix(got.Canonical, "pi-exact-v1:") || strings.Contains(got.Summary, "private") {
			t.Errorf("%s: %+v", cmd, got)
		}
	}
}
