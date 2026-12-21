package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// Event is the normalized subset shared by host hook adapters.
type Event struct {
	SessionID string          `json:"session_id,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	ToolInput json.RawMessage `json:"tool_input,omitempty"`
	EventName string          `json:"hook_event_name,omitempty"`
}

type Decision string

const (
	Allow     Decision = "allow"
	SoftWarn  Decision = "soft_warn"
	HardBlock Decision = "hard_block"
)

type Response struct {
	Decision  Decision `json:"decision"`
	LeaseID   string   `json:"lease_id,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Degraded  bool     `json:"degraded,omitempty"`
	ReceiptID string   `json:"receipt_id,omitempty"`
	Evidence  string   `json:"evidence,omitempty"`
	Freshness string   `json:"freshness,omitempty"`
}

// A repeated or case-folded decision field must not turn a malformed reply into a veto.
func ParseResponse(data []byte) (Response, error) {
	invalid := fmt.Errorf("invalid gate response")
	if len(data) > 16384 || !utf8.Valid(data) {
		return Response{}, invalid
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return Response{}, invalid
	}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] {
			return Response{}, invalid
		}
		seen[name] = true
		v, err := dec.Token()
		if err != nil {
			return Response{}, invalid
		}
		switch name {
		case "degraded":
			if _, ok := v.(bool); !ok {
				return Response{}, invalid
			}
		case "decision", "reason", "evidence", "receipt_id", "freshness", "lease_id":
			if _, ok := v.(string); !ok {
				return Response{}, invalid
			}
		default:
			return Response{}, invalid
		}
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return Response{}, invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return Response{}, invalid
	}
	var d Response
	if json.Unmarshal(data, &d) != nil || d.Degraded && d.Decision != Allow {
		return Response{}, invalid
	}
	switch d.Decision {
	case Allow, SoftWarn, HardBlock:
		return d, nil
	}
	return Response{}, invalid
}

func ParseEvent(data []byte) (Event, error) {
	if !utf8.Valid(data) {
		return Event{}, fmt.Errorf("invalid hook encoding")
	}
	var event Event
	if err := json.Unmarshal(data, &event); err != nil {
		return Event{}, fmt.Errorf("parse hook event: %w", err)
	}
	if strings.TrimSpace(event.ToolName) == "" || len(event.ToolName) > 256 || strings.ContainsAny(event.ToolName, "\x00\r\n") {
		return Event{}, fmt.Errorf("invalid tool name")
	}
	return event, nil
}
