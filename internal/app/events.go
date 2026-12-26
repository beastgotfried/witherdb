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
	"github.com/beastgotfried/witherdb/internal/privacy"
)

const receiptPrefix = "failure:"

type Recorded struct {
	EventID    string `json:"event_id"`
	Result     string `json:"result"`
	ReceiptID  string `json:"receipt_id,omitempty"`
	Duplicate  bool   `json:"duplicate,omitempty"`
	verifiedPi bool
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

func toolOutcome(code *int, failed, succeeded bool) string {
	if code != nil {
		if *code == 0 {
			return "succeeded"
		}
		return "failed"
	}
	if failed {
		return "failed"
	}
	if succeeded {
		return "succeeded"
	}
	return "unknown"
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
	result := toolOutcome(q.ExitCode, q.Failed, q.succeeded)
	if rejected {
		if strings.TrimSpace(q.Evidence) == "" {
			return Recorded{}, errors.New("review evidence is required")
		}
		result = "rejected"
	}
	verification := q.Observed && (q.Tool == "test" || q.Tool == "build" || q.Tool == "lint")
	operational := q.pi != nil && (q.Tool == "submit" || q.Tool == "shell" && q.ExitCode == nil)
	failure := rejected || (verification || operational) && result == "failed"
	evidence := ""
	if failure || !q.Observed || q.pi != nil && result == "failed" {
		evidence = gate.Redact(q.Evidence, 512)
		if failure && evidence == "" && q.Failed {
			evidence = "host reported tool failure"
		}
		if evidence == "" && q.ExitCode != nil && failure {
			evidence = fmt.Sprintf("%s exited with status %d", q.Tool, *q.ExitCode)
		}
	}
	id := q.EventID
	r := Recorded{EventID: id, Result: result}
	if failure {
		r.ReceiptID = id
	}
	identity := []any{p.Branch, p.Root, q.Host, q.SessionID, fp, q.Tool, result, q.ExitCode, q.Files, evidence}
	if q.pi != nil {
		identity = append(identity, q.pi.exact)
	}
	raw, _ := json.Marshal(identity)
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
	paired := false
	if q.pi != nil {
		paired, err = pairPi(ctx, tx, p, q, fp)
		if err != nil {
			return Recorded{}, err
		}
	}
	files := q.Snapshot
	if files == nil && len(q.Files) > 0 {
		files, err = gate.Snapshot(ctx, p.Root, q.Files)
		if err != nil {
			return Recorded{}, err
		}
	}
	// Post-tool bytes alone cannot identify the input that failed.
	if q.Observed && len(files) > 0 && (verification || rejected) {
		var before []byte
		err = tx.QueryRowContext(ctx, `SELECT payload->'dependencies' FROM event_log WHERE project_id=$1 AND branch=$2 AND event_type='pre_tool'
   AND payload->>'attempt'=$3 AND payload->>'action_fp'=$4 AND worktree_path=$5 AND host=$6 AND occurred_at>clock_timestamp()-interval '24 hours'
   ORDER BY occurred_at DESC LIMIT 1`, p.ID, p.Branch, q.EventID, fp, p.worktreeID(), q.Host).Scan(&before)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Recorded{}, err
		}
		var original map[string]string
		if err != nil || json.Unmarshal(before, &original) != nil || !maps.Equal(original, files) {
			files = nil
		}
	}
	primary := ""
	if len(files) > 0 && len(q.Files) > 0 {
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
	payload := map[string]any{"action_fp": fp, "kind": q.Kind, "result": result, "observed": q.Observed, "exit_code": q.ExitCode, "tool": gate.Redact(q.Tool, 128), "dependencies": files, "evidence": evidence}
	summary := gate.Redact(q.Tool, 128)
	if q.pi != nil {
		summary = q.pi.plan.Summary
		payload["summary"] = summary
		payload["exact_fp"] = q.pi.exact
		payload["family"] = q.pi.plan.Family
		payload["failure_class"] = q.pi.class
		payload["advisory_fp"] = q.pi.advisory
		payload["matched_pre"] = q.pi.matched
		payload["state_fp"] = q.pi.state
		payload["paired"] = paired
	}
	if err := event(ctx, tx, p, q, id, "tool_result", tier, payload); err != nil {
		return Recorded{}, err
	}
	if verification || rejected {
		if _, err := tx.ExecContext(ctx, `INSERT INTO verification_events(project_id,event_id,outcome) VALUES ($1,$2,$3)`, p.ID, id, result); err != nil {
			return Recorded{}, err
		}
	}
	if (verification || q.pi != nil && q.pi.previous != "") && result == "succeeded" && q.ExitCode != nil {
		if _, err = tx.ExecContext(ctx, "SELECT 1 FROM projects WHERE id=$1 FOR NO KEY UPDATE", p.ID); err != nil {
			return Recorded{}, err
		}
		prior, lookupErr := s.Store.LookupTx(ctx, tx, p.ID, p.Branch, receiptPrefix+fp)
		if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
			return Recorded{}, lookupErr
		}
		// A weak success can clear only the branch-local warning it supersedes.
		weak := q.pi != nil && q.pi.matched && !prior.Verified && prior.Branch == p.Branch && q.pi.previous == prior.Source
		if lookupErr == nil && prior.Kind == "FAILURE_RECEIPT" && (len(files) > 0 && maps.Equal(prior.Files, files) || paired || weak) {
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
		m := postgres.Memory{Key: receiptPrefix + fp, Kind: "FAILURE_RECEIPT", Text: summary + " " + evidence + " " + strings.Join(q.Files, " "), Verified: q.pi == nil || paired && q.strongPiFailure(), Files: files, Source: id}
		if err := s.putFailure(ctx, tx, p, m); err != nil {
			return Recorded{}, err
		}
	}
	if q.pi != nil {
		if err := s.publishPi(ctx, tx, p, q, fp, paired, &r); err != nil {
			return Recorded{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Recorded{}, err
	}
	return r, nil
}

func (s *Service) putFailure(ctx context.Context, tx *sql.Tx, p Project, m postgres.Memory) error {
	if !m.Verified {
		if _, err := tx.ExecContext(ctx, "SELECT 1 FROM projects WHERE id=$1 FOR NO KEY UPDATE", p.ID); err != nil {
			return err
		}
		prior, err := s.LookupTx(ctx, tx, p.ID, p.Branch, m.Key)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && prior.Verified {
			return nil
		}
	}
	_, err := s.PutTx(ctx, tx, p.ID, p.Branch, m)
	return err
}

func event(ctx context.Context, tx *sql.Tx, p Project, q Request, id, kind, tier string, fields any) error {
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if len(data) > 60000 {
		return errors.New("event too large")
	}
	// The last published revision is a trace reference, not a gate input.
	_, err = tx.ExecContext(ctx, `INSERT INTO event_log(project_id,branch,event_id,event_type,host,session_id,worktree_path,payload,retention)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8::jsonb || CASE WHEN $5='pi' AND $4 IN ('pre_tool','tool_result') THEN
 COALESCE((SELECT jsonb_build_object('index_generation',generation) FROM code_revisions WHERE project=$1 AND root=$7 ORDER BY generation DESC LIMIT 1),'{}'::jsonb)
 ELSE '{}'::jsonb END,$9)`, p.ID, p.Branch, id, kind, gate.Redact(q.Host, 64), gate.Redact(q.SessionID, 256), p.worktreeID(), data, tier)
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
	if m.Kind != "FAILURE_RECEIPT" || !m.Verified && len(m.Files) > 0 {
		return gate.Receipt{}, nil
	}
	rec := gate.Receipt{ID: m.Source, Files: m.Files}
	err = s.DB.QueryRowContext(ctx, `SELECT primary_target,evidence FROM failure_receipts WHERE project_id=$1 AND event_id=$2 AND action_fp=$3`, p.ID, m.Source, fp).Scan(&rec.Primary, &rec.Evidence)
	rec.Evidence = gate.Redact(rec.Evidence, 512)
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
	rec, epoch, err := s.currentReceipt(ctx, p, fp)
	if err != nil {
		return hooks.Response{}, err
	}
	if (q.Observed || len(q.Files) > 0) && rec.ID != "" && !sameTargets(q.Files, rec) {
		rec.Primary = ""
		rec.Files = nil
	}
	decision := gate.Decide(ctx, p.Root, rec, q.Override)
	if ctx.Err() != nil {
		return hooks.Response{}, ctx.Err()
	}
	if decision.ReceiptID == "" && !q.Observed {
		return decision, nil
	}
	var files map[string]string
	if q.Observed && decision.Decision != hooks.HardBlock && len(q.Files) > 0 && q.EventID != "" {
		files, _ = gate.Snapshot(ctx, p.Root, q.Files)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return hooks.Response{}, err
	}
	defer tx.Rollback()
	if err := postgres.PinEvidence(ctx, tx); err != nil {
		return hooks.Response{}, err
	}
	if decision.ReceiptID != "" {
		// Reject a stale positive if another writer resolved the receipt during the file read.
		var head int64
		if err := tx.QueryRowContext(ctx, `SELECT head_seq FROM branches WHERE project_id=$1 AND name=$2 AND state='ACTIVE' FOR SHARE`, p.ID, p.Branch).Scan(&head); err != nil || head != epoch {
			return Unavailable(), nil
		}
		if decision.Decision == hooks.HardBlock && q.Observed && q.Host != "exec" {
			err := tx.QueryRowContext(ctx, `DELETE FROM hook_overrides WHERE project_id=$1 AND branch=$2 AND worktree_path=$3 AND receipt_id=$4 AND expires_at>clock_timestamp() RETURNING reason`, p.ID, p.Branch, p.worktreeID(), rec.ID).Scan(&q.Override)
			if err == nil {
				decision.Decision = hooks.Allow
				decision.Reason = "one-time override"
				files = rec.Files
			} else if !errors.Is(err, sql.ErrNoRows) {
				return hooks.Response{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE failure_receipts SET hits=hits+1 WHERE project_id=$1 AND event_id=$2`, p.ID, rec.ID); err != nil {
			return hooks.Response{}, err
		}
	}
	kind, tier := "gate", "operational"
	if q.Observed {
		kind = "pre_tool"
		if decision.ReceiptID == "" {
			tier = "ephemeral"
		}
	}
	decision.ReceiptID = privacy.Mask(decision.ReceiptID)
	if err := event(ctx, tx, p, q, randomID(), kind, tier, map[string]any{"action_fp": fp, "attempt": q.EventID, "dependencies": files, "receipt_id": decision.ReceiptID, "decision": decision.Decision, "override_reason": gate.Redact(q.Override, 512)}); err != nil {
		return hooks.Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return hooks.Response{}, err
	}
	return decision, nil
}

func sameTargets(files []string, r gate.Receipt) bool {
	if len(files) != len(r.Files) || len(files) == 0 || files[0] != r.Primary {
		return false
	}
	seen := make(map[string]bool, len(files))
	for _, path := range files {
		if seen[path] || r.Files[path] == "" {
			return false
		}
		seen[path] = true
	}
	return true
}
