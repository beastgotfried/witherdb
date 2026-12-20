package hooks

import (
	"encoding/json"
	"fmt"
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
	Reason    string   `json:"reason,omitempty"`
	Degraded  bool     `json:"degraded,omitempty"`
	ReceiptID string   `json:"receipt_id,omitempty"`
	Evidence  string   `json:"evidence,omitempty"`
	Freshness string   `json:"freshness,omitempty"`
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
