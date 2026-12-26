package app

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/piscope"
	"github.com/beastgotfried/witherdb/internal/postgres"
)

func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (s *Service) PiWaits() uint64 { return s.waited.Load() }

// A waiter never treats an in-flight call as proof of failure. It checks the
// committed outcome and samples the worktree again before it can deny a retry.
type piFlight struct {
	owner   string
	done    chan struct{}
	expires time.Time
}

type piFlights struct {
	mu      sync.Mutex
	entries map[string]*piFlight
	waiters int
}

func (f *piFlights) acquire(ctx context.Context, key, owner string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.entries == nil {
		f.entries = make(map[string]*piFlight)
	}
	now := time.Now()
	for k, e := range f.entries {
		if !now.Before(e.expires) {
			close(e.done)
			delete(f.entries, k)
		}
	}
	if e := f.entries[key]; e != nil {
		if e.owner == owner {
			return false, nil
		}
		// Leave handler slots for results, even during a synchronized burst.
		if f.waiters >= 24 {
			return false, errFlightBusy
		}
		f.waiters++
		f.mu.Unlock()
		timer := time.NewTimer(1600 * time.Millisecond)
		defer timer.Stop()
		var err error
		select {
		case <-e.done:
		case <-ctx.Done():
			err = ctx.Err()
		case <-timer.C:
			err = errFlightBusy
		}
		f.mu.Lock()
		f.waiters--
		return true, err
	}
	if len(f.entries) >= 1024 {
		return false, errFlightBusy
	}
	f.entries[key] = &piFlight{owner: owner, done: make(chan struct{}), expires: now.Add(30 * time.Second)}
	return false, nil
}

var errFlightBusy = errors.New("Pi action coordination unavailable")

func (f *piFlights) finish(key, owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if owner == "" {
		return
	}
	// A command can change its environment digest or invalidate discovery.
	// Only its paired attempt may release the original waiters.
	if e := f.entries[key]; e != nil && e.owner == owner {
		delete(f.entries, key)
		close(e.done)
		return
	}
	for k, e := range f.entries {
		if e.owner == owner {
			delete(f.entries, k)
			close(e.done)
			return
		}
	}
}

type piEvidence struct {
	plan                piscope.Plan
	class, state, exact string
	advisory            string
	matched             bool
	warned              string
	previous            string
}

type piVerdict struct {
	ID    string
	State string
	Class string
}

func (s *Service) piTool(ctx context.Context, p Project, a AgentEvent, q Request) (hooks.Response, error) {
	e := a.Event
	plan := piscope.Analyze(e.Action)
	q.Tool = plan.Tool
	q.Action = plan.Canonical
	q.pi = &piEvidence{plan: plan, class: e.FailureClass, exact: gate.Fingerprint(q.Kind, p.Dir, e.Action)}
	fp, err := fingerprint(p, q)
	if err != nil {
		return Unavailable(), err
	}
	key := p.ID + ":" + p.worktreeID() + ":" + fp + ":" + a.Environment
	eligible := plan.Eligible && q.EventID != "" && validDigest(a.Environment) && len(e.Files) == len(q.Files)
	if a.Phase != "pre" {
		defer s.flights.finish(key, q.EventID)
	}
	if eligible {
		if a.Phase == "pre" {
			waited, err := s.flights.acquire(ctx, key, q.EventID)
			if err != nil {
				return Unavailable(), err
			}
			if waited {
				s.waited.Add(1)
			}
		}
		snapshot, err := piscope.ExecutionSnapshot(ctx, p.Root, p.Dir, plan)
		if err == nil {
			q.pi.state = gate.Digest([]byte(snapshot + ":" + a.Environment))
		}
	}
	// An incomplete user-supplied path list must never replace worktree evidence.
	q.Files = nil
	if a.Phase == "pre" {
		d, err := s.piCheck(ctx, p, q, fp, key)
		if err != nil || d.Degraded || d.Decision == hooks.HardBlock || q.pi.state == "" {
			s.flights.finish(key, q.EventID)
		}
		return d, err
	}
	if q.Failed || q.ExitCode != nil && *q.ExitCode != 0 {
		q.Evidence = piDiagnostic(e.FailureClass, q.ExitCode)
		if plan.Tool != "shell" || q.ExitCode == nil {
			q.pi.advisory = piscope.AdvisorySnapshot(ctx, p.Root, p.Dir)
		}
	}
	r, err := s.record(ctx, p, q, false)
	if err != nil {
		return Unavailable(), err
	}
	d := hooks.Response{Decision: hooks.Allow}
	if r.ReceiptID != "" && !r.Duplicate {
		d.Reason = "Observed " + plan.Summary + " failure. " + piAdvice(e.FailureClass, plan.Tool) + " Receipt: " + r.ReceiptID
		if q.pi.warned != "" {
			d.Reason = "Prior failure. This attempt also failed. " + piAdvice(e.FailureClass, plan.Tool) + " Receipt: " + r.ReceiptID
		}
		if r.verifiedPi {
			d.Reason = "Confirmed " + e.FailureClass + " failure in " + plan.Summary + ". Change the failing input before retrying. Receipt: " + r.ReceiptID
		}
	}
	return d, nil
}

// The current event ID is the epoch for this action, not the branch head.
// A different action or a private note cannot evict this positive result.
func (s *Service) piLookup(ctx context.Context, p Project, fp, key, state string) (piVerdict, error) {
	var id string
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(event_id,'resolved') FROM pi_verdicts WHERE project_id=$1 AND worktree_path=$2 AND action_fp=$3 AND expires_at>clock_timestamp() ORDER BY (state_fp=$4) DESC, expires_at DESC LIMIT 1`, p.ID, p.worktreeID(), fp, state).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return piVerdict{}, nil
	}
	if err == nil && id == "resolved" {
		return piVerdict{Class: "resolved"}, nil
	}
	if err != nil {
		return piVerdict{}, err
	}
	return s.verdicts.load(ctx, key+":"+id, func() (piVerdict, time.Duration, error) {
		v := piVerdict{ID: id}
		err := s.DB.QueryRowContext(ctx, `SELECT state_fp,failure_class FROM pi_verdicts WHERE project_id=$1 AND worktree_path=$2 AND action_fp=$3 AND event_id=$4`, p.ID, p.worktreeID(), fp, id).Scan(&v.State, &v.Class)
		return v, time.Minute, err
	})
}

func (s *Service) piCheck(ctx context.Context, p Project, q Request, fp, key string) (hooks.Response, error) {
	v, err := s.piLookup(ctx, p, fp, key, q.pi.state)
	if err != nil {
		return Unavailable(), err
	}
	d := hooks.Response{Decision: hooks.Allow}
	if v.Class == "resolved" {
		d.Freshness = gate.Expired
	} else if v.ID != "" && q.pi.state != "" {
		if v.State == q.pi.state {
			d = hooks.Response{Decision: hooks.HardBlock, Freshness: gate.Fresh, ReceiptID: v.ID, Evidence: q.pi.plan.Summary + " " + v.Class + " failure", Reason: "Verified Pi failure with unchanged local inputs. Change the input or authorize one retry"}
		} else {
			d.Freshness = gate.Expired
		}
	} else {
		r, _, err := s.currentReceipt(ctx, p, fp)
		if err != nil {
			return Unavailable(), err
		}
		q.pi.previous = r.ID
		if r.ID != "" {
			d, err = s.piWarning(ctx, p, q, r)
			if err != nil {
				return Unavailable(), err
			}
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Unavailable(), err
	}
	defer tx.Rollback()
	if err = postgres.PinEvidence(ctx, tx); err != nil {
		return Unavailable(), err
	}
	if d.Decision == hooks.HardBlock {
		var live bool
		err = tx.QueryRowContext(ctx, `SELECT true FROM pi_verdicts v JOIN branches b ON b.project_id=v.project_id AND b.name=$6 AND b.state='ACTIVE'
   WHERE v.project_id=$1 AND v.worktree_path=$2 AND v.action_fp=$3 AND v.event_id=$4 AND v.state_fp=$5 AND v.expires_at>clock_timestamp() FOR SHARE OF v,b`, p.ID, p.worktreeID(), fp, v.ID, q.pi.state, p.Branch).Scan(&live)
		if err != nil {
			return Unavailable(), err
		}
		err = tx.QueryRowContext(ctx, `DELETE FROM hook_overrides WHERE project_id=$1 AND branch=$2 AND worktree_path=$3 AND receipt_id=$4 AND expires_at>clock_timestamp() RETURNING reason`, p.ID, p.Branch, p.worktreeID(), v.ID).Scan(&q.Override)
		if err == nil {
			d.Decision = hooks.Allow
			d.Reason = "one-time override"
		} else if !errors.Is(err, sql.ErrNoRows) {
			return Unavailable(), err
		}
	}
	if d.ReceiptID != "" {
		if _, err = tx.ExecContext(ctx, `UPDATE failure_receipts SET hits=hits+1 WHERE project_id=$1 AND event_id=$2`, p.ID, d.ReceiptID); err != nil {
			return Unavailable(), err
		}
	}
	fields := map[string]any{"action_fp": fp, "exact_fp": q.pi.exact, "attempt": q.EventID, "summary": q.pi.plan.Summary, "family": q.pi.plan.Family, "state_fp": q.pi.state, "previous_receipt": q.pi.previous, "decision": d.Decision, "receipt_id": d.ReceiptID, "override_reason": gate.Redact(q.Override, 512)}
	if err = event(ctx, tx, p, q, randomID(), "pre_tool", "operational", fields); err != nil {
		return Unavailable(), err
	}
	if err = tx.Commit(); err != nil {
		return Unavailable(), err
	}
	return d, nil
}

func pairPi(ctx context.Context, tx *sql.Tx, p Project, q Request, fp string) (bool, error) {
	if q.EventID == "" {
		return false, nil
	}
	var decision, prior, exact string
	err := tx.QueryRowContext(ctx, `SELECT payload->>'decision',COALESCE(payload->>'state_fp',''),COALESCE(payload->>'exact_fp',''),COALESCE(payload->>'receipt_id',''),COALESCE(payload->>'previous_receipt','') FROM event_log
 WHERE project_id=$1 AND branch=$2 AND host='pi' AND event_type='pre_tool' AND worktree_path=$3 AND payload->>'attempt'=$4 AND payload->>'action_fp'=$5 AND occurred_at>clock_timestamp()-interval '24 hours' ORDER BY occurred_at DESC LIMIT 1`, p.ID, p.Branch, p.worktreeID(), q.EventID, fp).Scan(&decision, &prior, &exact, &q.pi.warned, &q.pi.previous)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if decision == string(hooks.HardBlock) {
		return false, errors.New("Pi result follows denied execution")
	}
	q.pi.matched = exact == q.pi.exact && (decision == string(hooks.Allow) || decision == string(hooks.SoftWarn))
	if !q.pi.matched || decision != string(hooks.SoftWarn) {
		q.pi.warned = ""
	}
	return prior != "" && prior == q.pi.state && q.pi.matched, nil
}

func (q Request) strongPiFailure() bool {
	if q.ExitCode == nil || q.pi == nil || !q.pi.plan.Eligible {
		return false
	}
	if !q.Failed || q.succeeded {
		return false
	}
	switch q.pi.plan.Family {
	case piscope.FamilyPytest:
		return q.pi.class == "assertion" && *q.ExitCode == 1
	case piscope.FamilyGoSyntax:
		return q.pi.class == "compile" && *q.ExitCode == 2
	case piscope.FamilyGo, piscope.FamilyPythonSyntax:
		return q.pi.class == "compile" && *q.ExitCode == 1
	case piscope.FamilyTypeScript:
		return q.pi.class == "compile" && (*q.ExitCode == 1 || *q.ExitCode == 2)
	default:
		return false
	}
}

func (s *Service) publishPi(ctx context.Context, tx *sql.Tx, p Project, q Request, fp string, paired bool, record *Recorded) error {
	if q.ExitCode == nil || !paired {
		return nil
	}
	if *q.ExitCode == 0 {
		_, err := tx.ExecContext(ctx, `UPDATE pi_verdicts SET event_id=NULL, failure_class='resolved',expires_at=clock_timestamp()+interval '5 minutes'
  WHERE project_id=$1 AND worktree_path=$2 AND action_fp=$3`, p.ID, p.worktreeID(), fp)
		return err
	}
	if record.ReceiptID == "" || !q.strongPiFailure() {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO pi_verdicts(project_id,worktree_path,action_fp,state_fp,event_id,failure_class,expires_at) VALUES($1,$2,$3,$4,$5,$6,clock_timestamp()+interval '5 minutes')
 ON CONFLICT(project_id,worktree_path,action_fp,state_fp) DO UPDATE SET event_id=excluded.event_id,failure_class=excluded.failure_class,expires_at=excluded.expires_at`, p.ID, p.worktreeID(), fp, q.pi.state, q.EventID, q.pi.class)
	record.verifiedPi = err == nil
	return err
}

func (s *Service) piOverrideVisible(ctx context.Context, p Project, id string) bool {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pi_verdicts v JOIN agent_sessions a ON a.project_id=v.project_id AND a.worktree_path=v.worktree_path
 WHERE v.project_id=$1 AND v.worktree_path=$2 AND v.event_id=$3 AND a.branch=$4 AND a.host='pi' AND a.ended_at IS NULL AND v.expires_at>clock_timestamp())`, p.ID, p.worktreeID(), id, p.Branch).Scan(&ok)
	return err == nil && ok
}
