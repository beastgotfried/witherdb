package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

type Caller func(context.Context, string, json.RawMessage) (any, error)

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Schema      map[string]any `json:"inputSchema"`
}

func define(name, description, fields string, required ...string) tool {
	props := map[string]any{}
	for _, field := range strings.Fields(fields) {
		var schema any = map[string]any{"type": "string", "minLength": 1}
		switch field {
		case "files", "symbols":
			schema = map[string]any{"type": "array", "maxItems": 32, "items": map[string]string{"type": "string"}}
		case "line", "column", "as_of", "limit":
			schema = map[string]any{"type": "integer", "minimum": 1}
		}
		props[field] = schema
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return tool{Name: "wither_" + name, Description: description, Schema: schema}
}

var tools = []tool{
	define("query", "Search visible memories. Optional paths are relative to the project root.", "query files symbols line column as_of limit", "query"),
	define("put", "Store a private unverified note on the current task branch.", "key text kind files symbols", "key", "text"),
	define("check_action", "Check an exact command or edit. This does not run it.", "action kind files override_reason", "action"),
	define("record_dead_end", "Retrieve a failure receipt from an observed action. An agent cannot certify its own failure.", "event_id", "event_id"),
	define("report_warn_outcome", "Report AVOIDED_FAILURE or IGNORED_AND_SUCCEEDED for a visible receipt.", "receipt_id outcome", "receipt_id", "outcome"),
	define("fork", "Fork a private child of the configured branch.", "name workflow", "name"),
	define("merge", "Merge verified records from a direct child. Return conflicts without overwriting them.", "name", "name"),
	define("drop", "Drop a direct child branch.", "name", "name"),
	define("stats", "Show scoped project statistics.", ""),
	define("index_history", "List recent indexed content changes in this worktree. Path IDs and file hashes only.", "limit"),
}

func parseCall(data json.RawMessage) (string, json.RawMessage, error) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	invalid := errors.New("invalid tool name or arguments")
	if json.Unmarshal(data, &call) != nil {
		return "", nil, invalid
	}
	if len(call.Arguments) == 0 {
		call.Arguments = json.RawMessage(`{}`)
	}
	var args map[string]any
	if json.Unmarshal(call.Arguments, &args) != nil || args == nil {
		return "", nil, invalid
	}
	for _, t := range tools {
		if t.Name != call.Name {
			continue
		}
		props := t.Schema["properties"].(map[string]any)
		required, _ := t.Schema["required"].([]string)
		for _, field := range required {
			if _, ok := args[field]; !ok {
				return "", nil, invalid
			}
		}
		for field, val := range args {
			property, ok := props[field].(map[string]any)
			if !ok {
				return "", nil, invalid
			}
			switch property["type"] {
			case "integer":
				n, ok := val.(float64)
				if !ok || n < 1 || float64(int64(n)) != n {
					return "", nil, invalid
				}
			case "array":
				arr, ok := val.([]any)
				if !ok || len(arr) > 32 {
					return "", nil, invalid
				}
				for _, item := range arr {
					if _, ok := item.(string); !ok {
						return "", nil, invalid
					}
				}
			default:
				s, ok := val.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return "", nil, invalid
				}
			}
		}
		return strings.TrimPrefix(call.Name, "wither_"), call.Arguments, nil
	}
	return "", nil, invalid
}
