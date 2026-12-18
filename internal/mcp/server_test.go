package mcp

import (
	"bytes"
	"strings"
	"testing"
)

func TestServeStdioInitializeAndTools(t *testing.T) {
	input := `{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
	var output bytes.Buffer
	if err := NewServer().ServeStdio(strings.NewReader(input), &output); err != nil {
		t.Fatalf("ServeStdio() error = %v", err)
	}
	if !strings.Contains(output.String(), `"protocolVersion":"2024-11-05"`) || !strings.Contains(output.String(), `wither_query`) {
		t.Fatalf("output = %s", output.String())
	}
}
