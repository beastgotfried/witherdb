package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/beastgotfried/witherdb/internal/app"
	"github.com/beastgotfried/witherdb/internal/daemon"
	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/integration"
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
			event := app.AgentEvent{Host: host, Phase: phase, Parent: os.Getenv("WITHERDB_BRANCH"), Event: e}
			if event.Validate() == nil {
				decision = sendHook(event)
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

func sendHook(event app.AgentEvent) hooks.Response {
	wait := 3 * time.Second
	if event.Phase == "pre" {
		wait = 300 * time.Millisecond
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
