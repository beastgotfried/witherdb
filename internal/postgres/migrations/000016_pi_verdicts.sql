ALTER TABLE agent_sessions ADD COLUMN pi_started bigint NOT NULL DEFAULT 0;

-- A null event ID records a successful observation, never a veto.
CREATE TABLE pi_verdicts (
    project_id text NOT NULL,
    worktree_path text NOT NULL,
    action_fp text NOT NULL,
    state_fp text NOT NULL CHECK (length(state_fp)=64),
    event_id text,
    failure_class text NOT NULL CHECK (failure_class IN ('assertion','resolved')),
    CHECK ((failure_class='resolved') = (event_id IS NULL)),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (project_id, worktree_path, action_fp, state_fp),
    FOREIGN KEY (project_id,event_id) REFERENCES failure_receipts(project_id,event_id)
);
CREATE INDEX pi_verdicts_expiry ON pi_verdicts(expires_at);
CREATE INDEX pi_verdicts_receipt ON pi_verdicts(project_id,event_id);
