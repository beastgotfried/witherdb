package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/pispool"
)

func TestPiReplayWithoutStart(t *testing.T) {
	ctx, s, p := fixture(t)
	dir := filepath.Join(t.TempDir(), "runtime")
	a := AgentEvent{Host: "pi", Phase: "post"}
	a.Event.CWD = p.Root
	a.Event.RunID = "no-start"
	a.Event.SessionID = "no-start"
	a.Event.ToolID = "1"
	a.Event.ToolName = "read"
	a.Event.Action = "read private-file"
	a.Event.Succeeded = true
	for i := 0; i < 2; i++ {
		if err := QueuePi(ctx, dir, a); err != nil {
			t.Fatal(err)
		}
		if n, err := s.DrainPi(ctx, dir); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if i == 0 {
			if _, err := s.BeginRun(ctx, p, a, "live"); err != nil {
				t.Fatal(err)
			}
		}
	}
	var count int
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM action_attempts WHERE branch=$1 AND result='succeeded' AND exit_code IS NULL", "offline-"+a.Branch(p)).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestPiOfflineReplay(t *testing.T) {
	ctx, s, p := fixture(t)
	run, a := piRun(t, ctx, s, p, "offline")
	dir := filepath.Join(t.TempDir(), "runtime")
	a.Event.ToolID = "lost"
	a.Phase = "failure"
	a.Event.Failed = true
	a.Event.FailureClass = "assertion"
	code := 1
	a.Event.ExitCode = &code
	a.Event.Evidence = "private command contents"
	for i := 0; i < 2; i++ {
		if err := QueuePi(ctx, dir, a); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "pi-spool", "*.json"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var r pispool.Record
	if json.Unmarshal(data, &r) != nil || strings.Contains(string(data), "private command") || strings.Contains(string(data), p.Root) || strings.Contains(string(data), "offline") || strings.Contains(string(data), "-q") {
		t.Fatal("unsafe queue record")
	}
	if err = s.replayPi(ctx, r); err != nil {
		t.Fatal(err)
	}
	if n, err := New(s.DB).DrainPi(ctx, dir); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, err := s.DrainPi(ctx, dir); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	var attempts, events, receipts, verdicts int
	if err := s.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM action_attempts),(SELECT count(*) FROM event_log WHERE event_type='tool_result' AND payload->>'replayed'='true'),(SELECT count(*) FROM failure_receipts),(SELECT count(*) FROM pi_verdicts)`).Scan(&attempts, &events, &receipts, &verdicts); err != nil || attempts != 1 || events != 1 || receipts != 1 || verdicts != 0 {
		t.Fatal(attempts, events, receipts, verdicts, err)
	}
	if d, err := piCall(ctx, s, run, a, "pre", "retry"); err != nil || d.Decision == hooks.HardBlock {
		t.Fatal(d, err)
	}
	r.Fingerprint = strings.Repeat("d", 64)
	if err := s.replayPi(ctx, r); err == nil {
		t.Fatal("acknowledged conflicting replay")
	}
	a.Event.ToolID = "online"
	a.Event.Evidence = "host reported exit code 1"
	if _, err := s.AgentTool(ctx, run, a); err != nil {
		t.Fatal(err)
	}
	if err := QueuePi(ctx, dir, a); err != nil {
		t.Fatal(err)
	}
	if n, err := s.DrainPi(ctx, dir); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM action_attempts").Scan(&attempts); err != nil || attempts != 2 {
		t.Fatal(attempts, err)
	}
}
