package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/beastgotfried/witherdb/internal/gate"
)

const protocolVersion = "2024-11-05"

type Server struct{ Call Caller }

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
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
		if res := s.handle(context.Background(), scanner.Bytes()); res != nil {
			if err := encoder.Encode(res); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func (s *Server) handle(ctx context.Context, data []byte) *response {
	res := &response{JSONRPC: "2.0"}
	var req request
	if !json.Valid(data) {
		res.Error = &rpcError{-32700, "invalid JSON"}
		return res
	}
	if json.Unmarshal(data, &req) != nil || req.JSONRPC != "2.0" || req.Method == "" {
		res.Error = &rpcError{-32600, "invalid request"}
		return res
	}
	if req.ID == nil {
		return nil
	}
	var id any
	if json.Unmarshal(req.ID, &id) != nil {
		res.Error = &rpcError{-32600, "invalid ID"}
		return res
	}
	switch id.(type) {
	case string, float64:
		res.ID = req.ID
	default:
		res.Error = &rpcError{-32600, "invalid ID"}
		return res
	}
	switch req.Method {
	case "initialize":
		var params struct {
			Version string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &params) != nil {
			res.Error = &rpcError{-32602, "invalid initialization"}
			break
		}
		switch params.Version {
		case "2025-03-26", "2025-06-18", "2025-11-25":
		default:
			params.Version = protocolVersion
		}
		res.Result = map[string]any{"protocolVersion": params.Version, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "witherdb", "version": "0.1.0"}}
	case "ping":
		res.Result = struct{}{}
	case "tools/list":
		res.Result = map[string]any{"tools": tools}
	case "tools/call":
		name, args, err := parseCall(req.Params)
		if err != nil {
			res.Error = &rpcError{-32602, err.Error()}
			break
		}
		if name == "check_action" && s.Call == nil {
			res.Result = map[string]any{"isError": false, "content": []map[string]string{{"type": "text", "text": `{"decision":"allow","degraded":true,"reason":"GATE_UNAVAILABLE"}`}}}
			break
		}
		text := "witherDB is unavailable. Check project registration and database connectivity."
		success := false
		if s.Call != nil {
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			value, callErr := s.Call(callCtx, name, bytes.Clone(args))
			cancel()
			if callErr == nil {
				if b, marshalErr := json.Marshal(value); marshalErr == nil {
					text = string(b)
					success = true
				}
			} else if name == "check_action" {
				text = `{"decision":"allow","degraded":true,"reason":"GATE_UNAVAILABLE"}`
				success = true
			} else {
				text = gate.Redact(callErr.Error(), 1024)
			}
		}
		res.Result = map[string]any{"isError": !success, "content": []map[string]string{{"type": "text", "text": text}}}
	default:
		res.Error = &rpcError{-32601, "method not found"}
	}
	return res
}
