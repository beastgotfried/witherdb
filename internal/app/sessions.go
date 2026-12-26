package app

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/postgres"
	"github.com/beastgotfried/witherdb/internal/privacy"
)

type Session struct {
	Host      string     `json:"host"`
	SessionID string     `json:"session_id"`
	RunID     string     `json:"run_id"`
	Branch    string     `json:"branch"`
	Parent    string     `json:"parent"`
	Workflow  string     `json:"workflow"`
	State     string     `json:"state"`
	Active    bool       `json:"active"`
	Started   time.Time  `json:"started_at"`
	Ended     *time.Time `json:"ended_at,omitempty"`
}

func (s *Service) sessions(ctx context.Context, p Project, limit int) ([]Session, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.host,s.session_id,s.run_id,s.branch,b.parent,b.workflow,b.state,
 s.ended_at IS NULL AND s.expires_at>clock_timestamp(),s.started_at,s.ended_at FROM agent_sessions s
 JOIN branches b ON s.project_id=b.project_id AND s.branch=b.name
 WHERE s.project_id=$1 AND s.worktree_path=$2 ORDER BY s.started_at DESC,s.branch LIMIT $3`, p.ID, p.worktreeID(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var v Session
		if err = rows.Scan(&v.Host, &v.SessionID, &v.RunID, &v.Branch, &v.Parent, &v.Workflow, &v.State, &v.Active, &v.Started, &v.Ended); err != nil {
			return nil, err
		}
		v.SessionID = privacy.Mask(v.SessionID)
		v.RunID = privacy.Mask(v.RunID)
		v.Branch = privacy.Mask(v.Branch)
		v.Parent = privacy.Mask(v.Parent)
		v.Workflow = privacy.Mask(v.Workflow)
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Service) SessionBranch(ctx context.Context, p Project, host, session, run string) (string, error) {
	if run == "" {
		run = session
	}
	var branch string
	err := s.DB.QueryRowContext(ctx, `SELECT s.branch FROM agent_sessions s JOIN branches b ON b.project_id=s.project_id AND b.name=s.branch
 WHERE s.project_id=$1 AND s.worktree_path=$2 AND s.host=$3 AND s.session_id=$4 AND s.run_id=$5 AND b.state='ACTIVE' AND s.ended_at IS NULL AND s.expires_at>clock_timestamp()`, p.ID, p.worktreeID(), host, session, run).Scan(&branch)
	if err != nil {
		return "", errors.New("no active host session for this worktree")
	}
	return branch, nil
}

func (s *Service) CurrentBranch(ctx context.Context, p Project) (string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT branch FROM agent_sessions WHERE project_id=$1 AND worktree_path=$2 AND ended_at IS NULL AND expires_at>clock_timestamp() ORDER BY started_at DESC LIMIT 2`, p.ID, p.worktreeID())
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var branches []string
	for rows.Next() {
		var branch string
		if err := rows.Scan(&branch); err != nil {
			return "", err
		}
		branches = append(branches, branch)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(branches) == 0 {
		return "", sql.ErrNoRows
	}
	if len(branches) > 1 {
		return "", errors.New("multiple active host sessions require explicit MCP identity")
	}
	return branches[0], nil
}

func (s *Service) authorize(ctx context.Context, p Project, q Request) (any, error) {
	if privacy.Mask(q.ReceiptID) != q.ReceiptID {
		return nil, errors.New("invalid receipt ID")
	}
	reason := gate.Redact(q.Override, 512)
	if reason == "" || reason == "[redacted]" {
		return nil, errors.New("provide a non-sensitive override reason")
	}
	if _, err := s.byID(ctx, p, q.ReceiptID); err != nil && !s.piOverrideVisible(ctx, p, q.ReceiptID) {
		return nil, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = postgres.PinEvidence(ctx, tx); err != nil {
		return nil, err
	}
	var expires time.Time
	if err = tx.QueryRowContext(ctx, `INSERT INTO hook_overrides(project_id,branch,worktree_path,receipt_id,reason,expires_at)
 SELECT project_id,branch,worktree_path,$4,$5,clock_timestamp()+interval '5 minutes' FROM agent_sessions
 WHERE project_id=$1 AND branch=$2 AND worktree_path=$3 AND ended_at IS NULL AND expires_at>clock_timestamp()
 ON CONFLICT(project_id,branch,worktree_path,receipt_id) DO UPDATE SET reason=excluded.reason,expires_at=excluded.expires_at RETURNING expires_at`, p.ID, p.Branch, p.worktreeID(), q.ReceiptID, reason).Scan(&expires); err != nil {
		return nil, errors.New("override requires an active hook session")
	}
	if err = event(ctx, tx, p, q, randomID(), "override_authorized", "operational", map[string]any{"receipt_id": q.ReceiptID, "reason": reason, "expires_at": expires}); err != nil {
		return nil, err
	}
	return map[string]any{"receipt_id": q.ReceiptID, "expires_at": expires}, tx.Commit()
}
