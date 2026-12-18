package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
)

const protocolVersion = "2024-11-05"

type Server struct{}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func NewServer() *Server { return &Server{} }

func (s *Server) ServeStdio(in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	encoder := json.NewEncoder(out)
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			if err := encoder.Encode(response{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "invalid JSON"}}); err != nil {
				return err
			}
			continue
		}
		if req.ID == nil || string(req.ID) == "null" {
			continue
		}
		res := s.handle(req)
		if err := encoder.Encode(res); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (s *Server) handle(req request) response {
	base := response{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		base.Result = map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": "witherdb", "version": "0.1.0"},
		}
	case "notifications/initialized":
		return response{}
	case "tools/list":
		base.Result = map[string]any{"tools": []any{
			map[string]any{"name": "wither_query", "description": "Query project memory.", "inputSchema": objectSchema(map[string]any{"query": map[string]string{"type": "string"}}, []string{"query"})},
			map[string]any{"name": "wither_check_action", "description": "Check an action before execution.", "inputSchema": objectSchema(map[string]any{"action": map[string]string{"type": "string"}}, []string{"action"})},
		}}
	case "tools/call":
		base.Result = map[string]any{"content": []map[string]string{{"type": "text", "text": "witherDB MCP tool is available; project persistence follows the next service milestone."}}}
	default:
		base.Error = &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
	return base
}

func objectSchema(properties map[string]any, required []string) map[string]any {
	return map[string]any{"type": "object", "properties": properties, "required": required}
}
