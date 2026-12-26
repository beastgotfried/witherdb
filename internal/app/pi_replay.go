package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/piscope"
	"github.com/beastgotfried/witherdb/internal/pispool"
	"github.com/beastgotfried/witherdb/internal/postgres"
)

func QueuePi(ctx context.Context, dir string, a AgentEvent) error {
	if a.Host != "pi" || a.Phase != "failure" && a.Phase != "post" || a.Validate() != nil {
		return pispool.ErrInvalid
	}
	p, err := Locate(ctx, a.Event.CWD, a.Parent)
	if err != nil {
		return err
	}
	p.Branch = a.Branch(p)
	q := a.toolRequest(p)
	e := a.Event
	r := pispool.Record{ProjectID: p.ID, WorktreeID: p.worktreeID(), Branch: p.Branch, EventID: q.EventID, Kind: q.Kind, Tool: q.Tool, Summary: q.Tool, Failed: q.Failed, Succeeded: q.succeeded, ExitCode: q.ExitCode, OccurredAt: time.Now().UTC()}
	if r.EventID == "" {
		r.EventID = gate.Digest([]byte(randomID()))
	}
	if e.ToolName == "bash" {
		plan := piscope.Analyze(e.Action)
		r.Tool, r.Summary, q.Action = plan.Tool, plan.Summary, plan.Canonical
	}
	r.Fingerprint, err = fingerprint(p, q)
	if err != nil {
		return err
	}
	r.Exact = gate.Fingerprint(q.Kind, p.Dir, e.Action)
	if q.ExitCode != nil {
		r.Evidence = fmt.Sprintf("host reported exit code %d", *q.ExitCode)
	} else if q.Failed {
		r.Evidence = "host reported tool failure"
	}
	switch e.FailureClass {
	case "assertion", "compile", "lint":
		r.Evidence = e.FailureClass + " failure; " + r.Evidence
	}
	return pispool.Enqueue(ctx, dir, r)
}

func (s *Service) DrainPi(ctx context.Context, dir string) (int, error) {
	return pispool.Drain(ctx, dir, 16, s.replayPi)
}

// A delayed result cannot prove what was on disk. Keep it as history, never
// replace current memory or issue a verdict, even when a pre-event exists.
func (s *Service) replayPi(ctx context.Context, r pispool.Record) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = postgres.PinEvidence(ctx, tx); err != nil {
		return err
	}
	var registered bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worktrees WHERE project_id=$1 AND path=$2) FROM projects WHERE id=$1 FOR NO KEY UPDATE`, r.ProjectID, r.WorktreeID).Scan(&registered); err != nil {
		return err
	}
	if !registered {
		return errors.New("unknown Pi replay worktree")
	}
	var state string
	err = tx.QueryRowContext(ctx, `SELECT state FROM branches WHERE project_id=$1 AND name=$2`, r.ProjectID, r.Branch).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		// No session started during the outage. Keep this orphan outside the
		// live branch namespace so a future start can still establish its parent.
		r.Branch = "offline-" + r.Branch
		if _, err = s.ForkTx(ctx, tx, r.ProjectID, "main", r.Branch, r.Branch); err != nil && !errors.Is(err, postgres.ErrBranchExists) {
			return err
		}
	} else if err != nil {
		return err
	}
	result := toolOutcome(r.ExitCode, r.Failed, r.Succeeded)
	verification := r.Tool == "test" || r.Tool == "build" || r.Tool == "lint"
	failure := verification && result == "failed"
	identity, _ := json.Marshal([]any{r.WorktreeID, r.Branch, r.Fingerprint, r.Exact, r.Kind, r.Tool, result, r.ExitCode, r.Evidence})
	row, err := tx.ExecContext(ctx, `INSERT INTO action_attempts(project_id,branch,event_id,action_fp,request_hash,kind,result,exit_code) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, r.ProjectID, r.Branch, r.EventID, r.Fingerprint, gate.Digest(identity), r.Kind, result, r.ExitCode)
	if err != nil {
		return err
	}
	if n, _ := row.RowsAffected(); n == 0 {
		var matches bool
		err = tx.QueryRowContext(ctx, `SELECT branch IN ($3,$4) AND action_fp=$5 AND kind=$6 AND result=$7 AND exit_code IS NOT DISTINCT FROM $8 AND EXISTS (
   SELECT 1 FROM (SELECT * FROM event_log UNION ALL SELECT * FROM protected_events) e WHERE e.project_id=$1 AND e.event_id=$2 AND e.host='pi' AND e.event_type='tool_result' AND e.worktree_path=$9 AND COALESCE(e.payload->>'exact_fp',e.payload->>'action_fp')=$10 AND e.payload->>'tool'=$11)
   FROM action_attempts WHERE project_id=$1 AND event_id=$2`, r.ProjectID, r.EventID, r.Branch, "offline-"+r.Branch, r.Fingerprint, r.Kind, result, r.ExitCode, r.WorktreeID, r.Exact, r.Tool).Scan(&matches)
		if err != nil {
			return err
		}
		if !matches {
			return pispool.ErrConflict
		}
		return nil
	}
	tier := "operational"
	if failure {
		tier = "protected"
	}
	payload, err := json.Marshal(map[string]any{"action_fp": r.Fingerprint, "exact_fp": r.Exact, "kind": r.Kind, "result": result, "observed": true, "replayed": true, "paired": false, "observed_at": r.OccurredAt, "tool": r.Tool, "exit_code": r.ExitCode, "summary": r.Summary, "evidence": r.Evidence})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO event_log(project_id,branch,event_id,event_type,host,session_id,worktree_path,payload,retention) VALUES($1,$2,$3,'tool_result','pi','',$4,$5,$6)`, r.ProjectID, r.Branch, r.EventID, r.WorktreeID, payload, tier)
	if err != nil {
		return err
	}
	if verification {
		if _, err = tx.ExecContext(ctx, `INSERT INTO verification_events(project_id,event_id,outcome) VALUES($1,$2,$3)`, r.ProjectID, r.EventID, result); err != nil {
			return err
		}
	}
	if failure {
		if _, err = tx.ExecContext(ctx, `INSERT INTO failure_receipts(project_id,event_id,action_fp,error_signature,primary_target,evidence,dependencies) VALUES($1,$2,$3,$4,'',$5,'{}')`, r.ProjectID, r.EventID, r.Fingerprint, gate.ErrorSignature(r.Evidence), r.Evidence); err != nil {
			return err
		}
	}
	return tx.Commit()
}
