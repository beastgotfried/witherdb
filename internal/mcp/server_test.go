package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestToolRouting(t *testing.T) {
	var calls int
	s := &Server{Call: func(_ context.Context, name string, args json.RawMessage) (any, error) {
		calls++
		if name != "query" || string(args) != `{"query":"foo"}` {
			t.Fatalf("unexpected call %s %s", name, args)
		}
		return map[string]string{"result": "found"}, nil
	}}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"wither_query","arguments":{"query":"foo"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"wither_put","arguments":{"verified":true}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"wither_query","arguments":{"query":"foo","branch":"other"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"bad"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"ping"}`,
	}, "\n")
	var out bytes.Buffer
	if err := s.ServeStdio(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || strings.Count(out.String(), "\n") != 5 || !strings.Contains(out.String(), "found") || strings.Count(out.String(), "-32602") != 3 {
		t.Fatal(out.String())
	}
}

func TestUnavailableCheckFailsOpen(t *testing.T) {
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wither_check_action","arguments":{"action":"go test"}}}` + "\n"
	var out bytes.Buffer
	if err := NewServer().ServeStdio(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `"isError":true`) || !strings.Contains(out.String(), `degraded`) {
		t.Fatal(out.String())
	}
}

func TestToolErrorsMaskPII(t *testing.T) {
	server := Server{Call: func(context.Context, string, json.RawMessage) (any, error) {
		return nil, errors.New("open /home/privatelogin/app for privateperson@example.org")
	}}
	var out bytes.Buffer
	if err := server.ServeStdio(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wither_query","arguments":{"query":"x"}}}`), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "private") || !strings.Contains(out.String(), "open [HOME]/app for [EMAIL]") {
		t.Fatal(out.String())
	}
}

func TestUnavailableQueryRemainsError(t *testing.T) {
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wither_query","arguments":{"query":"x"}}}` + "\n"
	var out bytes.Buffer
	if err := NewServer().ServeStdio(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"isError":true`) {
		t.Fatal(out.String())
	}
}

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
