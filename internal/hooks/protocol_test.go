package hooks

import "testing"

func TestParseEvent(t *testing.T) {
	event, err := ParseEvent([]byte(`{"session_id":"s1","tool_name":"Bash"}`))
	if err != nil {
		t.Fatalf("ParseEvent() error = %v", err)
	}
	if event.SessionID != "s1" || event.ToolName != "Bash" {
		t.Fatalf("got %#v", event)
	}
}

func TestParseEventRejectsInvalidJSON(t *testing.T) {
	if _, err := ParseEvent([]byte("{")); err == nil {
		t.Fatal("ParseEvent() accepted invalid JSON")
	}
}
