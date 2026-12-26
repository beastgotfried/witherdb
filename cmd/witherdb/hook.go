package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/beastgotfried/witherdb/internal/app"
	"github.com/beastgotfried/witherdb/internal/daemon"
	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/integration"
	"github.com/beastgotfried/witherdb/internal/piscope"
)

func hook(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 2 {
		return errors.New("usage: witherdb hook HOST PHASE")
	}
	host, phase := args[0], args[1]
	decision := app.Unavailable()
	data, err := io.ReadAll(io.LimitReader(in, 1<<20+1))
	if err == nil {
		if e, err := integration.Decode(host, phase, data); err == nil {
			if e.CWD == "" {
				e.CWD, _ = os.Getwd()
			}
			e.Evidence = gate.Redact(e.Evidence, 512)
			dir, _ := daemon.RuntimeDir()
			leaseID := e.LeaseID
			if host != "pi" && leaseID == "" && phase != "end" && phase != "subend" {
				leaseID = loadLease(dir, host, e.SessionID, e.RunID)
			}
			event := app.AgentEvent{Host: host, Phase: phase, Parent: os.Getenv("WITHERDB_BRANCH"), LeaseID: leaseID, Event: e}
			if event.Validate() == nil {
				if host == "pi" && e.ToolName == "bash" && piscope.Analyze(e.Action).Eligible {
					ctx, cancel := context.WithTimeout(context.Background(), piscope.CompilerBudget)
					if p, err := app.Locate(ctx, e.CWD, event.Parent); err == nil {
						event.Environment = piscope.EnvironmentAt(ctx, p.Root, p.Dir, e.Action)
					}
					cancel()
				}
				decision = sendHook(event)
				if decision.Degraded && host == "pi" && (phase == "post" || phase == "failure") {
					ctx, cancel := context.WithTimeout(context.Background(), 450*time.Millisecond)
					if err := app.QueuePi(ctx, dir, event); err != nil {
						decision.Reason = "GATE_UNAVAILABLE; Pi observation queue error"
					} else {
						decision.Reason = "GATE_UNAVAILABLE; Pi observation queued"
					}
					cancel()
				}
				if host != "pi" {
					saveLease(dir, event, decision)
				}
			}
		}
	}
	if decision.Degraded {
		fmt.Fprintln(os.Stderr, "witherDB: GATE_UNAVAILABLE")
	} else if decision.Evidence != "" {
		decision.Reason += "; receipt: " + decision.ReceiptID + "; evidence: " + decision.Evidence
	}
	return integration.Respond(host, phase, decision, out)
}

func leaseFile(dir, host, session, run string) string {
	return filepath.Join(dir, "lease-"+gate.Digest([]byte(host+"\x00"+session+"\x00"+run))+".json")
}
func loadLease(dir, host, session, run string) string {
	if dir == "" {
		return ""
	}
	data, err := os.ReadFile(leaseFile(dir, host, session, run))
	if err != nil {
		return ""
	}
	return string(data)
}
func saveLease(dir string, event app.AgentEvent, response hooks.Response) {
	if dir == "" {
		return
	}
	path := leaseFile(dir, event.Host, event.Event.SessionID, event.Event.RunID)
	if response.LeaseID != "" {
		_ = os.WriteFile(path, []byte(response.LeaseID), 0600)
	}
	if event.Phase == "end" || event.Phase == "subend" {
		_ = os.Remove(path)
	}
}

func sendHook(event app.AgentEvent) hooks.Response {
	wait := 3 * time.Second
	// Leave room inside Pi's 5s process timeout for discovery and a durable enqueue.
	if event.Host == "pi" && (event.Phase == "post" || event.Phase == "failure") {
		wait = 2400 * time.Millisecond
	}
	if event.Phase == "pre" {
		wait = 300 * time.Millisecond
		if event.Host == "pi" && event.Event.ToolName == "bash" {
			wait = 2500 * time.Millisecond
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	dir, err := daemon.RuntimeDir()
	if err != nil {
		return app.Unavailable()
	}
	if event.Phase == "start" || event.Phase == "substart" {
		if _, err = daemon.Start(ctx, dir); err != nil {
			return app.Unavailable()
		}
	}
	d, err := daemon.Send(ctx, dir, event)
	if err != nil || ctx.Err() != nil {
		return app.Unavailable()
	}
	return d
}
