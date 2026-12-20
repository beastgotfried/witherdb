package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/postgres"
)

const receiptPrefix = "failure:"

type Recorded struct {
	EventID   string `json:"event_id"`
	Result    string `json:"result"`
	ReceiptID string `json:"receipt_id,omitempty"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func fingerprint(p Project, q Request) (string, error) {
	if strings.TrimSpace(q.Action) == "" || len(q.Action) > 65536 {
		return "", errors.New("action requires 1 to 65536 bytes")
	}
	switch q.Kind {
	case "CMD", "EDIT", "MIGRATION", "DEPLOY":
	default:
		return "", errors.New("unknown action kind")
	}
	return gate.Fingerprint(q.Kind, p.Dir, q.Action), nil
}

func (s *Service) record(ctx context.Context, p Project, q Request, rejected bool) (Recorded, error) {
	fp, err := fingerprint(p, q)
	if err != nil {
		return Recorded{}, err
	}
	if q.EventID == "" {
		q.EventID = randomID()
	}
	if len(q.EventID) > 256 || strings.TrimSpace(q.EventID) == "" || gate.Redact(q.EventID, 256) != q.EventID {
		return Recorded{}, errors.New("invalid event ID")
	}
	result := "unknown"
	if q.ExitCode != nil {
		result = "succeeded"
		if *q.ExitCode != 0 {
			result = "failed"
		}
	} else if q.Failed {
		result = "failed"
	}
	if rejected {
		if strings.TrimSpace(q.Evidence) == "" {
			return Recorded{}, errors.New("review evidence is required")
		}
		result = "rejected"
	}
	verification := q.Tool == "test" || q.Tool == "build" || q.Tool == "lint"
	failure := rejected || (verification && q.ExitCode != nil && *q.ExitCode != 0)
	evidence := ""
	if failure {
		evidence = gate.Redact(q.Evidence, 512)
		if evidence == "" && q.ExitCode != nil {
			evidence = fmt.Sprintf("%s exited with status %d", q.Tool, *q.ExitCode)
		}
	}
	id := q.EventID
	r := Recorded{EventID: id, Result: result}
	if failure {
		r.ReceiptID = id
	}
	raw, _ := json.Marshal([]any{p.Branch, p.Root, q.Host, q.SessionID, fp, q.Tool, result, q.ExitCode, q.Files, evidence})
	requestHash := gate.Digest(raw)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Recorded{}, err
	}
	defer tx.Rollback()
	if err := postgres.PinEvidence(ctx, tx); err != nil {
		return Recorded{}, err
	}
	row, err := tx.ExecContext(ctx, `INSERT INTO action_attempts(project_id,branch,event_id,action_fp,request_hash,kind,result,exit_code) SELECT $1,$2,$3,$4,$5,$6,$7,$8 FROM branches WHERE project_id=$1 AND name=$2 AND state='ACTIVE' ON CONFLICT DO NOTHING`, p.ID, p.Branch, id, fp, requestHash, q.Kind, result, q.ExitCode)
	if err != nil {
		return Recorded{}, err
	}
	if n, _ := row.RowsAffected(); n == 0 {
		var stored string
		if err := tx.QueryRowContext(ctx, "SELECT request_hash FROM action_attempts WHERE project_id=$1 AND event_id=$2", p.ID, id).Scan(&stored); err != nil {
			return Recorded{}, errors.New("unknown or closed branch")
		}
		if stored != requestHash {
			return Recorded{}, errors.New("event ID conflict")
		}
		r.Duplicate = true
		return r, nil
	}
	files := q.Snapshot
	if files == nil && len(q.Files) > 0 {
		files, err = gate.Snapshot(ctx, p.Root, q.Files)
		if err != nil {
			return Recorded{}, err
		}
	}
	primary := ""
	if len(q.Files) > 0 {
		primary, err = gate.Relative(p.Root, q.Files[0])
		if err != nil {
			return Recorded{}, err
		}
	}
	tier := "ephemeral"
	if verification {
		tier = "operational"
	}
	if failure {
		tier = "protected"
	}
	payload := map[string]any{"action_fp": fp, "kind": q.Kind, "result": result, "exit_code": q.ExitCode, "tool": gate.Redact(q.Tool, 128), "dependencies": files, "evidence": evidence}
	if err := event(ctx, tx, p, q, id, "tool_result", tier, payload); err != nil {
		return Recorded{}, err
	}
	if verification || rejected {
		if _, err := tx.ExecContext(ctx, `INSERT INTO verification_events(project_id,event_id,outcome) VALUES ($1,$2,$3)`, p.ID, id, result); err != nil {
			return Recorded{}, err
		}
	}
	if verification && result == "succeeded" {
		if _, err = tx.ExecContext(ctx, "SELECT 1 FROM projects WHERE id=$1 FOR NO KEY UPDATE", p.ID); err != nil {
			return Recorded{}, err
		}
		prior, lookupErr := s.Store.LookupTx(ctx, tx, p.ID, p.Branch, receiptPrefix+fp)
		if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
			return Recorded{}, lookupErr
		}
		if lookupErr == nil && prior.Kind == "FAILURE_RECEIPT" && len(files) > 0 && maps.Equal(prior.Files, files) {
			prior.Kind = "RESOLVED"
			prior.Text = ""
			prior.Source = id
			if _, err = s.Store.PutTx(ctx, tx, p.ID, p.Branch, prior); err != nil {
				return Recorded{}, err
			}
		}
	}
	if failure {
		deps, _ := json.Marshal(files)
		if _, err := tx.ExecContext(ctx, `INSERT INTO failure_receipts(project_id,event_id,action_fp,error_signature,primary_target,evidence,dependencies) VALUES($1,$2,$3,$4,$5,$6,$7)`, p.ID, id, fp, gate.ErrorSignature(evidence), primary, evidence, deps); err != nil {
			return Recorded{}, err
		}
		m := postgres.Memory{Key: receiptPrefix + fp, Kind: "FAILURE_RECEIPT", Text: gate.Redact(q.Tool, 128) + " " + evidence + " " + strings.Join(q.Files, " "), Verified: true, Files: files, Source: id}
		if _, err := s.Store.PutTx(ctx, tx, p.ID, p.Branch, m); err != nil {
			return Recorded{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Recorded{}, err
	}
	return r, nil
}

func event(ctx context.Context, tx *sql.Tx, p Project, q Request, id, kind, tier string, fields any) error {
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if len(data) > 60000 {
		return errors.New("event too large")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO event_log(project_id,branch,event_id,event_type,host,session_id,worktree_path,payload,retention) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, p.ID, p.Branch, id, kind, gate.Redact(q.Host, 64), gate.Redact(q.SessionID, 256), p.Root, data, tier)
	return err
}

func (s *Service) receipt(ctx context.Context, p Project, fp string) (gate.Receipt, error) {
	m, err := s.Store.Lookup(ctx, p.ID, p.Branch, receiptPrefix+fp)
	if errors.Is(err, sql.ErrNoRows) {
		return gate.Receipt{}, nil
	}
	if err != nil {
		return gate.Receipt{}, err
	}
	if !m.Verified || m.Kind != "FAILURE_RECEIPT" {
		return gate.Receipt{}, nil
	}
	rec := gate.Receipt{ID: m.Source, Files: m.Files}
	err = s.DB.QueryRowContext(ctx, `SELECT primary_target,evidence FROM failure_receipts WHERE project_id=$1 AND event_id=$2 AND action_fp=$3`, p.ID, m.Source, fp).Scan(&rec.Primary, &rec.Evidence)
	return rec, err
}

func (s *Service) byID(ctx context.Context, p Project, id string) (gate.Receipt, error) {
	var fp string
	if err := s.DB.QueryRowContext(ctx, "SELECT action_fp FROM failure_receipts WHERE project_id=$1 AND event_id=$2", p.ID, id).Scan(&fp); err != nil {
		return gate.Receipt{}, errors.New("receipt not visible")
	}
	rec, err := s.receipt(ctx, p, fp)
	if err != nil || rec.ID != id {
		return gate.Receipt{}, errors.New("receipt not visible")
	}
	return rec, nil
}

func (s *Service) check(ctx context.Context, p Project, q Request) (hooks.Response, error) {
	fp, err := fingerprint(p, q)
	if err != nil {
		return hooks.Response{}, err
	}
	rec, err := s.receipt(ctx, p, fp)
	if err != nil {
		return hooks.Response{}, err
	}
	decision := gate.Decide(ctx, p.Root, rec, q.Override)
	if ctx.Err() != nil {
		return hooks.Response{}, ctx.Err()
	}
	if decision.ReceiptID != "" {
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return hooks.Response{}, err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `UPDATE failure_receipts SET hits=hits+1 WHERE project_id=$1 AND event_id=$2`, p.ID, rec.ID); err != nil {
			return hooks.Response{}, err
		}
		if err := event(ctx, tx, p, q, randomID(), "gate", "operational", map[string]any{"receipt_id": rec.ID, "decision": decision.Decision, "override_reason": gate.Redact(q.Override, 512)}); err != nil {
			return hooks.Response{}, err
		}
		if err := tx.Commit(); err != nil {
			return hooks.Response{}, err
		}
	}
	return decision, nil
}
