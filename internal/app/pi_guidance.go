package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/piscope"
)

func piDiagnostic(class string, code *int) string {
	switch class {
	case "timeout":
		return "host reported a timeout; no exit code"
	case "empty_suite":
		return "test output reported no test files; exit code 1"
	}
	status := "host reported tool failure without an exit code"
	if code != nil {
		status = fmt.Sprintf("host reported exit code %d", *code)
	}
	if class != "" {
		return class + " failure; " + status
	}
	return status
}

func piAdvice(class, tool string) string {
	switch class {
	case "timeout":
		return "The command timed out. Check the time limit or run a smaller check. This does not establish a code failure."
	case "empty_suite":
		return "No test files found. Check test discovery before changing the implementation."
	}
	switch tool {
	case "test", "build", "lint", "submit":
		return "Check the first failing step and its diagnostic before repeating the command."
	default:
		return "No exit code was available. Check the process status before repeating the command."
	}
}

// Branch memory identifies a possible retry; only the private, recent host
// observation can supply advice. A missing digest never establishes freshness.
func (s *Service) piWarning(ctx context.Context, p Project, q Request, r gate.Receipt) (hooks.Response, error) {
	allow := hooks.Response{Decision: hooks.Allow}
	var observed, class string
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(payload->>'advisory_fp',''),COALESCE(payload->>'failure_class','')
 FROM event_log WHERE project_id=$1 AND event_id=$2 AND branch=$3 AND worktree_path=$4 AND host='pi' AND event_type='tool_result'
 AND payload->>'exact_fp'=$5 AND payload->>'matched_pre'='true' AND payload->>'result'='failed'
 AND occurred_at>clock_timestamp()-interval '5 minutes'`, p.ID, r.ID, p.Branch, p.worktreeID(), q.pi.exact).Scan(&observed, &class)
	if errors.Is(err, sql.ErrNoRows) {
		return allow, nil
	}
	if err != nil {
		return allow, err
	}
	if observed == "" || observed != piscope.AdvisorySnapshot(ctx, p.Root, p.Dir) {
		return allow, nil
	}
	return hooks.Response{Decision: hooks.SoftWarn, ReceiptID: r.ID, Reason: "Prior failure. " + piAdvice(class, q.Tool), Evidence: r.Evidence, Freshness: gate.Unknown}, nil
}
