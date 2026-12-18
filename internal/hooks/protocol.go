package hooks

import (
	"encoding/json"
	"fmt"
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
	Decision Decision `json:"decision"`
	Reason   string   `json:"reason,omitempty"`
	Degraded bool     `json:"degraded,omitempty"`
}

func ParseEvent(data []byte) (Event, error) {
	var event Event
	if err := json.Unmarshal(data, &event); err != nil {
		return Event{}, fmt.Errorf("parse hook event: %w", err)
	}
	if len(data) == 0 {
		return Event{}, fmt.Errorf("parse hook event: empty input")
	}
	return event, nil
}
