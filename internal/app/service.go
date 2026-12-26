package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/beastgotfried/witherdb/internal/codeindex"
	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/postgres"
	"github.com/beastgotfried/witherdb/internal/privacy"
)

type Service struct {
	postgres.Store
	receipts cache[gate.Receipt]
	queries  cache[ranking]
	verdicts cache[piVerdict]
	flights  piFlights
	waited   atomic.Uint64
}

type Request struct {
	Branch    string            `json:"branch,omitempty"`
	Name      string            `json:"name,omitempty"`
	Workflow  string            `json:"workflow,omitempty"`
	Key       string            `json:"key,omitempty"`
	Text      string            `json:"text,omitempty"`
	Kind      string            `json:"kind,omitempty"`
	Query     string            `json:"query,omitempty"`
	Action    string            `json:"action,omitempty"`
	Override  string            `json:"override_reason,omitempty"`
	Evidence  string            `json:"evidence,omitempty"`
	EventID   string            `json:"event_id,omitempty"`
	Outcome   string            `json:"outcome,omitempty"`
	ReceiptID string            `json:"receipt_id,omitempty"`
	Files     []string          `json:"files,omitempty"`
	Symbols   []string          `json:"symbols,omitempty"`
	Line      int               `json:"line,omitempty"`
	Column    int               `json:"column,omitempty"`
	Limit     int               `json:"limit,omitempty"`
	AsOf      int64             `json:"as_of,omitempty"`
	ExitCode  *int              `json:"exit_code,omitempty"`
	Verified  bool              `json:"verified,omitempty"`
	Tool      string            `json:"tool,omitempty"`
	Source    string            `json:"source,omitempty"`
	Observed  bool              `json:"-"`
	Host      string            `json:"-"`
	SessionID string            `json:"-"`
	Failed    bool              `json:"-"`
	Snapshot  map[string]string `json:"-"`
	succeeded bool
	pi        *piEvidence
}

func New(db *sql.DB) *Service { return &Service{Store: postgres.Store{DB: db}} }

func Unavailable() hooks.Response {
	return hooks.Response{Decision: hooks.Allow, Degraded: true, Reason: "GATE_UNAVAILABLE"}
}

func (s *Service) Call(ctx context.Context, p Project, op string, q Request) (any, error) {
	if q.Branch != "" {
		p.Branch = q.Branch
	}
	if q.Host == "" {
		q.Host = "cli"
		if q.Source == "exec" {
			q.Host = "exec"
			q.Observed = true
		}
	}
	if len(q.Files) > gate.MaxFiles || len(q.Symbols) > 32 || len(q.Text) > 8192 || len(q.Query) > 4096 || q.AsOf < 0 || q.Limit < 0 || q.Limit > 100 || q.Line < 0 || q.Column < 0 {
		return nil, errors.New("invalid size, limit, position or sequence")
	}
	for i, f := range q.Files {
		rel, err := gate.Relative(p.Root, f)
		if err != nil || len(rel) > 1024 || privacy.Mask(rel) != rel {
			return nil, errors.New("invalid worktree path")
		}
		q.Files[i] = rel
	}
	for _, symbol := range q.Symbols {
		if len(symbol) > 512 || strings.TrimSpace(symbol) == "" || gate.Redact(symbol, 512) != symbol {
			return nil, errors.New("invalid symbol")
		}
	}
	if q.Limit == 0 {
		q.Limit = 10
	}
	if q.Kind == "" {
		if op == "put" {
			q.Kind = "EPISODE"
		} else {
			q.Kind = "CMD"
		}
	}
	if err := p.Validate(ctx, s.DB); err != nil {
		return nil, err
	}
	switch op {
	case "branches":
		branches, err := s.Branches(ctx, p.ID)
		for i, b := range branches {
			branches[i] = publicBranch(b)
		}
		return branches, err
	case "sessions":
		return s.sessions(ctx, p, q.Limit)
	case "override":
		return s.authorize(ctx, p, q)
	case "fork":
		if privacy.Mask(q.Name) != q.Name || privacy.Mask(q.Workflow) != q.Workflow {
			return nil, errors.New("personal data in branch or workflow name")
		}
		b, err := s.Fork(ctx, p.ID, p.Branch, q.Name, q.Workflow)
		return publicBranch(b), err
	case "drop", "merge", "diff":
		var parent string
		if err := s.DB.QueryRowContext(ctx, "SELECT COALESCE(parent,'') FROM branches WHERE project_id=$1 AND name=$2", p.ID, q.Name).Scan(&parent); err != nil || parent != p.Branch {
			return nil, errors.New("expected a direct child of the current branch")
		}
		if op == "drop" {
			return map[string]string{"dropped": privacy.Mask(q.Name)}, s.Drop(ctx, p.ID, q.Name)
		}
		if op == "merge" {
			conflicts, err := s.Merge(ctx, p.ID, q.Name)
			for i, key := range conflicts {
				conflicts[i] = privacy.Mask(key)
			}
			return map[string]any{"merged": err == nil && len(conflicts) == 0, "conflicts": conflicts}, err
		}
		list, err := s.Visible(ctx, p.ID, q.Name, q.AsOf)
		if err != nil {
			return nil, err
		}
		out := list[:0]
		for _, m := range list {
			if m.Branch == q.Name {
				out = append(out, publicMemory(m))
			}
		}
		return out, nil
	case "put", "verify":
		m, err := s.memory(ctx, p, q, op == "verify")
		return publicMemory(m), err
	case "list", "receipts":
		list, err := s.Visible(ctx, p.ID, p.Branch, q.AsOf)
		if err != nil {
			return nil, err
		}
		out := list[:0]
		for _, m := range list {
			if op == "list" || m.Kind == "FAILURE_RECEIPT" {
				out = append(out, publicMemory(m))
			}
		}
		return out, nil
	case "query":
		return s.query(ctx, p, q)
	case "index":
		return codeindex.Sync(ctx, s.DB, p.ID, p.Root)
	case "index_history":
		return codeindex.History(ctx, s.DB, p.ID, p.Root, q.Limit)
	case "scope":
		if len(q.Files) != 1 {
			return nil, errors.New("scope requires one file")
		}
		return codeindex.Resolve(ctx, s.DB, p.ID, p.Root, q.Files[0], max(q.Line, 1), max(q.Column, 1))
	case "check_action":
		return s.check(ctx, p, q)
	case "record":
		return s.record(ctx, p, q, false)
	case "reject":
		if q.Source != "trusted_reviewer" {
			return nil, errors.New("reject requires trusted reviewer authorization")
		}
		return s.record(ctx, p, q, true)
	case "record_dead_end":
		r, err := s.byID(ctx, p, q.EventID)
		r.Primary = privacy.Mask(r.Primary)
		r.ID = privacy.Mask(r.ID)
		r.Files = publicFiles(r.Files)
		return r, err
	case "report_warn_outcome":
		if q.Outcome != "AVOIDED_FAILURE" && q.Outcome != "IGNORED_AND_SUCCEEDED" {
			return nil, errors.New("unsupported warning outcome")
		}
		if _, err := s.byID(ctx, p, q.ReceiptID); err != nil {
			return nil, err
		}
		_, err := s.DB.ExecContext(ctx, `INSERT INTO warning_outcomes(project_id,receipt_id,branch,outcome) VALUES($1,$2,$3,$4)`, p.ID, q.ReceiptID, p.Branch, q.Outcome)
		return map[string]string{"outcome": q.Outcome}, err
	case "stats", "events":
		return s.history(ctx, p, op, q.Limit)
	default:
		return nil, errors.New("unknown operation")
	}
}

func (s *Service) memory(ctx context.Context, p Project, q Request, verify bool) (postgres.Memory, error) {
	var m postgres.Memory
	if strings.HasPrefix(q.Key, receiptPrefix) || strings.TrimSpace(q.Key) == "" || gate.Redact(q.Key, 256) != q.Key {
		return m, errors.New("invalid or reserved memory key")
	}
	if verify {
		current, err := s.Lookup(ctx, p.ID, p.Branch, q.Key)
		if err != nil {
			return m, err
		}
		if current.Branch != p.Branch {
			return m, errors.New("verify only a local record")
		}
		if len(current.Files) > 0 && gate.Freshness(ctx, p.Root, "", current.Files) != gate.Fresh {
			return m, errors.New("cannot verify stale evidence")
		}
		m = current
		m.Verified = true
	} else {
		switch q.Kind {
		case "EPISODE", "INVARIANT", "SYMBOL_FACT":
		default:
			return m, errors.New("invalid memory kind")
		}
		if p.Branch == "main" && !q.Verified {
			return m, errors.New("fork a private branch before writing an unverified note")
		}
		q.Text = gate.Redact(q.Text, 8192)
		if q.Text == "" || q.Text == "[redacted]" {
			return m, errors.New("memory is empty or contains sensitive data")
		}
		hashes, err := gate.Snapshot(ctx, p.Root, q.Files)
		if err != nil {
			return m, err
		}
		m = postgres.Memory{Key: q.Key, Kind: q.Kind, Text: strings.TrimSpace(q.Text + " " + strings.Join(q.Files, " ") + " " + strings.Join(q.Symbols, " ")), Files: hashes, Symbols: q.Symbols, Verified: q.Verified}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return m, err
	}
	defer tx.Rollback()
	if err := postgres.PinEvidence(ctx, tx); err != nil {
		return m, err
	}
	if verify {
		var seq int64
		if err = tx.QueryRowContext(ctx, `SELECT seq FROM projects WHERE id=$1 FOR NO KEY UPDATE`, p.ID).Scan(&seq); err != nil {
			return m, err
		}
		if err = tx.QueryRowContext(ctx, `SELECT max(seq) FROM memory_versions WHERE project_id=$1 AND branch=$2 AND memory_key=$3`, p.ID, p.Branch, q.Key).Scan(&seq); err != nil || seq != m.Seq {
			return m, errors.New("memory changed during verification")
		}
	}
	m.Source = randomID()
	tier := "operational"
	if m.Verified {
		tier = "protected"
	}
	if err := event(ctx, tx, p, q, m.Source, "memory", tier, m); err != nil {
		return m, err
	}
	m, err = s.PutTx(ctx, tx, p.ID, p.Branch, m)
	if err != nil {
		return m, err
	}
	return m, tx.Commit()
}

func (s *Service) history(ctx context.Context, p Project, op string, limit int) (any, error) {
	if _, err := s.Lookup(ctx, p.ID, p.Branch, "@status"); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if op == "stats" {
		var events, attempts, receipts, memories int64
		err := s.DB.QueryRowContext(ctx, `SELECT
  (SELECT count(*) FROM event_log WHERE project_id=$1 AND branch=$2)+(SELECT count(*) FROM protected_events WHERE project_id=$1 AND branch=$2),
  (SELECT count(*) FROM action_attempts WHERE project_id=$1 AND branch=$2),
  (SELECT count(*) FROM failure_receipts f JOIN action_attempts a USING (project_id,event_id) WHERE a.project_id=$1 AND a.branch=$2),
  (SELECT count(*) FROM memory_versions WHERE project_id=$1 AND branch=$2)`, p.ID, p.Branch).Scan(&events, &attempts, &receipts, &memories)
		return map[string]any{"branch": privacy.Mask(p.Branch), "events": events, "attempts": attempts, "receipts": receipts, "memory_versions": memories}, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT event_id,event_type,occurred_at,retention,payload FROM (SELECT * FROM event_log UNION ALL SELECT * FROM protected_events) e WHERE project_id=$1 AND branch=$2 ORDER BY occurred_at DESC,event_id LIMIT $3`, p.ID, p.Branch, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []map[string]any{}
	for rows.Next() {
		var id, kind, tier string
		var at time.Time
		var data json.RawMessage
		if err := rows.Scan(&id, &kind, &at, &tier, &data); err != nil {
			return nil, fmt.Errorf("event: %w", err)
		}
		payload, err := publicPayload(data)
		if err != nil {
			return nil, err
		}
		events = append(events, map[string]any{"event_id": privacy.Mask(id), "type": kind, "occurred_at": at, "retention": tier, "payload": payload})
	}
	return events, rows.Err()
}
