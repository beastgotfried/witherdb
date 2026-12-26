package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/integration"
	"github.com/beastgotfried/witherdb/internal/postgres"
	"github.com/beastgotfried/witherdb/internal/privacy"
)

type AgentEvent struct {
	Host        string            `json:"host"`
	Phase       string            `json:"phase"`
	Parent      string            `json:"parent_branch"`
	LeaseID     string            `json:"lease_id,omitempty"`
	Environment string            `json:"environment,omitempty"`
	Event       integration.Event `json:"event"`
}

func (a AgentEvent) Validate() error {
	for _, id := range []string{a.Host, a.Event.SessionID, a.Event.RunID} {
		if len(id) > 256 || strings.TrimSpace(id) == "" || strings.ContainsAny(id, "\r\n\x00") {
			return errors.New("missing or invalid host identity")
		}
	}
	if a.Host == "pi" {
		e := a.Event
		failed := e.Failed || a.Phase == "failure"
		if e.Succeeded && failed {
			return errors.New("contradictory Pi status")
		}
		if code := e.ExitCode; code != nil && (*code < 0 || *code > 255 || (*code == 0 && failed) || (*code != 0 && e.Succeeded)) {
			return errors.New("contradictory Pi status")
		}
		switch e.FailureClass {
		case "", "assertion", "compile", "lint":
		case "timeout":
			if !failed || e.ExitCode != nil || e.ToolName != "bash" {
				return errors.New("invalid Pi timeout")
			}
		case "empty_suite":
			if !failed || e.ExitCode == nil || *e.ExitCode != 1 || e.ToolName != "bash" {
				return errors.New("invalid Pi empty suite")
			}
		default:
			return errors.New("invalid Pi failure class")
		}
	}
	if a.Environment != "" && !validDigest(a.Environment) {
		return errors.New("invalid execution environment")
	}
	if privacy.Mask(a.Parent) != a.Parent || privacy.Mask(a.Event.ParentID) != a.Event.ParentID {
		return errors.New("invalid parent identity")
	}
	if !integration.Supports(a.Host, a.Phase) || len(a.Event.ParentID) > 256 || len(a.Event.ToolID) > 1024 || len(a.Parent) > 1024 || len(a.LeaseID) > 64 || a.Event.ParentID == a.Event.RunID || gate.Redact(a.Event.SessionID, 256) != a.Event.SessionID || gate.Redact(a.Event.RunID, 256) != a.Event.RunID {
		return errors.New("invalid host or run")
	}
	if !filepath.IsAbs(a.Event.CWD) || len(a.Event.Files) > gate.MaxFiles || len(a.Event.Action) > 65536 || len(a.Event.ToolName) > 256 {
		return errors.New("invalid host action")
	}
	switch a.Phase {
	case "start", "end", "substart", "subend":
		return nil
	case "pre", "post", "failure":
		if a.Event.ToolName != "" && a.Event.Action != "" {
			return nil
		}
	}
	return errors.New("invalid event phase or tool")
}

func (a AgentEvent) branch(p Project, run string) string {
	// Include the worktree and session so reused host IDs cannot join private branches.
	session := a.Event.SessionID
	if a.Host == "opencode" {
		session = run
	}
	key, _ := json.Marshal([]string{p.ID, p.Root, a.Host, session, run})
	return "run-" + gate.Digest(key)[:32]
}

func (s *Service) BeginRun(ctx context.Context, p Project, a AgentEvent, lease string) (Project, error) {
	if err := a.Validate(); err != nil {
		return p, err
	}
	p.Branch = a.Branch(p)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	if err = postgres.PinEvidence(ctx, tx); err != nil {
		return p, err
	}
	// A run and its snapshot must both exist, or neither must exist.
	var registered bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worktrees WHERE project_id=$1 AND path=$2)
 FROM projects WHERE id=$1 AND repository_path=$3 FOR NO KEY UPDATE`, p.ID, p.worktreeID(), privacy.PathID(p.Repo)).Scan(&registered); err != nil {
		return p, err
	}
	parent := a.Parent
	if parent == "" {
		parent = "main"
	}
	workflow := p.Branch
	child := a.Event.SessionID != a.Event.RunID || a.Event.ParentID != ""
	var priorParent, priorLease string
	var wasOpen, explicitEnd bool
	var started int64
	err = tx.QueryRowContext(ctx, `SELECT b.parent,s.lease_id,s.ended_at IS NULL AND s.expires_at>clock_timestamp(),s.pi_started,COALESCE(s.ended_at<>s.expires_at,false) FROM agent_sessions s JOIN branches b ON b.project_id=s.project_id AND b.name=s.branch
 WHERE s.project_id=$1 AND s.host=$2 AND s.session_id=$3 AND s.run_id=$4 AND s.worktree_path=$5 AND s.branch=$6 AND b.state='ACTIVE' FOR UPDATE OF s`, p.ID, a.Host, a.Event.SessionID, a.Event.RunID, p.worktreeID(), p.Branch).Scan(&priorParent, &priorLease, &wasOpen, &started, &explicitEnd)
	switch {
	case err == nil:
		if a.Host == "pi" && (a.Event.PiStarted < started || a.Event.PiStarted == started && explicitEnd) {
			return p, errors.New("stale Pi session generation")
		}
		parent = priorParent
	case !errors.Is(err, sql.ErrNoRows):
		return p, err
	case child:
		parentID := a.Event.ParentID
		if parentID == "" {
			parentID = a.Event.SessionID
		}
		err = tx.QueryRowContext(ctx, `SELECT min(branch) FROM agent_sessions WHERE project_id=$1 AND host=$2 AND run_id=$3 AND (session_id=$4 OR $2='opencode') AND ended_at IS NULL AND expires_at>clock_timestamp() HAVING count(*)=1`, p.ID, a.Host, parentID, a.Event.SessionID).Scan(&parent)
		if err != nil {
			return p, errors.New("unknown or ambiguous parent session")
		}
		workflow = ""
	}
	if !registered {
		if !child || p.Root == p.Repo {
			return p, errors.New("unregistered worktree")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO worktrees(project_id,path) VALUES ($1,$2) ON CONFLICT DO NOTHING`, p.ID, p.worktreeID()); err != nil {
			return p, err
		}
	}
	if priorLease == "" {
		if _, err = s.ForkTx(ctx, tx, p.ID, parent, p.Branch, workflow); err != nil {
			return p, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_sessions(project_id,host,session_id,run_id,worktree_path,branch,lease_id,pi_started) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT(project_id,host,session_id,run_id,worktree_path) DO UPDATE SET lease_id=excluded.lease_id,pi_started=excluded.pi_started,expires_at=excluded.expires_at,ended_at=NULL`, p.ID, a.Host, a.Event.SessionID, a.Event.RunID, p.worktreeID(), p.Branch, lease, a.Event.PiStarted)
	if err != nil {
		return p, err
	}
	if !wasOpen || priorLease != lease {
		if priorLease != "" {
			if _, err = tx.ExecContext(ctx, `DELETE FROM hook_overrides WHERE project_id=$1 AND branch=$2 AND worktree_path=$3`, p.ID, p.Branch, p.worktreeID()); err != nil {
				return p, err
			}
		}
		if err = event(ctx, tx, p, Request{Host: a.Host, SessionID: a.Event.SessionID}, randomID(), "session_start", "operational", map[string]string{"parent": parent}); err != nil {
			return p, err
		}
	}
	return p, tx.Commit()
}

func (s *Service) RenewRun(ctx context.Context, p Project, lease string, started int64) (bool, error) {
	row, err := s.DB.ExecContext(ctx, `UPDATE agent_sessions SET expires_at=clock_timestamp()+interval '5 minutes'
 WHERE project_id=$1 AND branch=$2 AND lease_id=$3 AND pi_started=$4 AND ended_at IS NULL AND expires_at>clock_timestamp()`, p.ID, p.Branch, lease, started)
	if err != nil {
		return false, err
	}
	n, err := row.RowsAffected()
	return n == 1, err
}

func (s *Service) ExpireRuns(ctx context.Context) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM pi_verdicts WHERE ctid IN (SELECT ctid FROM pi_verdicts WHERE expires_at<=clock_timestamp() LIMIT 1024 FOR UPDATE SKIP LOCKED)`); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM hook_overrides WHERE ctid IN (SELECT ctid FROM hook_overrides WHERE expires_at<=clock_timestamp() LIMIT 1024 FOR UPDATE SKIP LOCKED)`); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `WITH expired AS (SELECT ctid FROM agent_sessions WHERE ended_at IS NULL AND expires_at<=clock_timestamp() ORDER BY expires_at LIMIT 1024 FOR UPDATE SKIP LOCKED)
 UPDATE agent_sessions SET ended_at=expires_at WHERE ctid IN (SELECT ctid FROM expired)`)
	return err
}

func (s *Service) EndRun(ctx context.Context, p Project, a AgentEvent, lease string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = postgres.PinEvidence(ctx, tx); err != nil {
		return err
	}
	if lease == "" || a.LeaseID != lease {
		return nil
	}
	row, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET ended_at=clock_timestamp() WHERE project_id=$1 AND host=$2 AND session_id=$3 AND run_id=$4 AND worktree_path=$5 AND lease_id=$6 AND ended_at IS NULL`, p.ID, a.Host, a.Event.SessionID, a.Event.RunID, p.worktreeID(), lease)
	if err != nil {
		return err
	}
	if n, _ := row.RowsAffected(); n > 0 {
		if _, err = tx.ExecContext(ctx, `DELETE FROM hook_overrides WHERE project_id=$1 AND branch=$2 AND worktree_path=$3`, p.ID, p.Branch, p.worktreeID()); err != nil {
			return err
		}
		if err = event(ctx, tx, p, Request{Host: a.Host, SessionID: a.Event.SessionID}, randomID(), "session_end", "operational", map[string]string{"branch": p.Branch}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func commandType(tool, action string) string {
	switch strings.ToLower(tool) {
	case "bash", "exec", "shell", "run_shell_command", "exec_command", "run_terminal_cmd", "pre_run_command", "post_run_command":
	default:
		return "other"
	}
	if strings.ContainsAny(action, ";&|<>`$\n") {
		return "shell"
	}
	words := strings.Fields(action)
	if len(words) == 0 {
		return "shell"
	}
	switch words[0] {
	case "pytest", "jest", "vitest":
		return "test"
	case "tsc", "gcc", "g++", "clang", "rustc":
		return "build"
	case "eslint", "golangci-lint", "ruff":
		return "lint"
	}
	if len(words) > 1 {
		switch words[0] + " " + words[1] {
		case "go test", "cargo test", "npm test", "pnpm test", "bun test", "yarn test":
			return "test"
		case "go build", "cargo build":
			return "build"
		case "go vet", "cargo clippy":
			return "lint"
		}
	}
	return "shell"
}

func (a AgentEvent) toolRequest(p Project) Request {
	e := a.Event
	if a.Phase == "failure" {
		e.Failed = true
	}
	if e.ExitCode != nil && (*e.ExitCode < 0 || *e.ExitCode > 255 || *e.ExitCode == 0 && e.Failed) {
		e.ExitCode = nil
	}
	q := Request{Observed: true, Host: a.Host, SessionID: e.SessionID, Tool: commandType(e.ToolName, e.Action), Action: e.Action, Kind: "CMD", Evidence: e.Evidence, ExitCode: e.ExitCode, Failed: e.Failed}
	switch strings.ToLower(e.ToolName) {
	case "write", "edit", "apply_patch", "write_file", "replace", "pre_write_code", "post_write_code":
		q.Kind = "EDIT"
	}
	if e.ToolID != "" {
		q.EventID = a.attemptID(p)
	}
	q.succeeded = a.Host == "pi" && e.Succeeded && !e.Failed
	return q
}

func (s *Service) AgentTool(ctx context.Context, p Project, a AgentEvent) (hooks.Response, error) {
	e := a.Event
	q := a.toolRequest(p)
	for _, path := range e.Files {
		if !filepath.IsAbs(path) {
			path = filepath.Join(p.Root, p.Dir, path)
		}
		rel, err := gate.Relative(p.Root, path)
		if err != nil || len(rel) > 1024 || privacy.Mask(rel) != rel {
			q.Files = nil
			break
		}
		q.Files = append(q.Files, rel)
	}
	if a.Host == "pi" && e.ToolName == "bash" {
		return s.piTool(ctx, p, a, q)
	}
	if a.Phase == "pre" {
		return s.check(ctx, p, q)
	}
	if len(q.Files) > 0 {
		hashes, err := gate.Snapshot(ctx, p.Root, q.Files)
		if err != nil {
			q.Files = nil
		} else {
			q.Snapshot = hashes
		}
	}
	if _, err := s.record(ctx, p, q, false); err != nil {
		return hooks.Response{}, err
	}
	return hooks.Response{Decision: hooks.Allow}, nil
}

func (a AgentEvent) attemptID(p Project) string {
	id, _ := json.Marshal([]string{p.ID, p.Branch, p.Root, a.Host, a.Event.ToolID})
	if a.Host == "pi" && a.Event.PiStarted > 0 {
		id, _ = json.Marshal([]any{p.ID, p.Branch, p.Root, a.Host, a.Event.ToolID, a.Event.PiStarted})
	}
	return gate.Digest(id)
}

func (a AgentEvent) Branch(p Project) string { return a.branch(p, a.Event.RunID) }
