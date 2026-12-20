CREATE TABLE event_log (
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    project_id text NOT NULL,
    branch text NOT NULL,
    event_id text NOT NULL,
    event_type text NOT NULL,
    host text NOT NULL,
    session_id text NOT NULL,
    worktree_path text NOT NULL,
    payload jsonb NOT NULL CHECK (pg_column_size(payload) <= 65536),
    retention text NOT NULL CHECK (retention IN ('ephemeral','operational','protected')),
    PRIMARY KEY (project_id, occurred_at, event_id),
    FOREIGN KEY (project_id, branch) REFERENCES branches(project_id, name)
) PARTITION BY RANGE (occurred_at);

CREATE INDEX event_log_branch_time ON event_log (project_id,branch,occurred_at DESC);
CREATE INDEX event_log_event ON event_log (project_id,event_id);

CREATE TABLE action_attempts (
    project_id text NOT NULL,
    branch text NOT NULL,
    event_id text NOT NULL,
    action_fp text NOT NULL,
    request_hash text NOT NULL,
    kind text NOT NULL,
    result text NOT NULL,
    exit_code integer,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (project_id,event_id),
    FOREIGN KEY (project_id,branch) REFERENCES branches(project_id,name)
);
CREATE INDEX action_expiry ON action_attempts (occurred_at);

CREATE TABLE protected_events (LIKE event_log INCLUDING DEFAULTS);
ALTER TABLE protected_events ADD PRIMARY KEY (project_id,event_id);
CREATE INDEX protected_branch ON protected_events(project_id, branch, occurred_at DESC);

CREATE TABLE failure_receipts (
    project_id text NOT NULL,
    event_id text NOT NULL,
    action_fp text NOT NULL,
    error_signature text NOT NULL,
    primary_target text NOT NULL,
    evidence text NOT NULL CHECK (octet_length(evidence) <= 512),
    hits bigint NOT NULL DEFAULT 0,
    dependencies jsonb NOT NULL,
    PRIMARY KEY (project_id,event_id),
    FOREIGN KEY (project_id,event_id) REFERENCES action_attempts(project_id,event_id)
);

CREATE TABLE verification_events (
    project_id text NOT NULL,
    event_id text NOT NULL,
    outcome text NOT NULL,
    PRIMARY KEY (project_id,event_id),
    FOREIGN KEY (project_id,event_id) REFERENCES action_attempts(project_id,event_id) ON DELETE CASCADE
);

CREATE TABLE warning_outcomes (
    project_id text NOT NULL,
    receipt_id text NOT NULL,
    branch text NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('AVOIDED_FAILURE','IGNORED_AND_SUCCEEDED')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (project_id,receipt_id) REFERENCES failure_receipts(project_id,event_id),
    FOREIGN KEY (project_id,branch) REFERENCES branches(project_id,name)
);

CREATE TABLE agent_sessions (
    project_id text NOT NULL,
    host text NOT NULL,
    session_id text NOT NULL,
    run_id text NOT NULL,
    worktree_path text NOT NULL,
    branch text NOT NULL,
    started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    ended_at timestamptz,
    lease_id text NOT NULL,
    PRIMARY KEY (project_id,host,session_id,run_id,worktree_path),
    FOREIGN KEY (project_id,branch) REFERENCES branches(project_id,name)
);

CREATE FUNCTION wither_partitions(today date) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    day date;
    child text;
BEGIN
    PERFORM pg_advisory_xact_lock(78239164120829332);
    FOR i IN 0..2 LOOP
        day := today+i;
        child := 'event_log_' || to_char(day, 'YYYYMMDD');
        IF to_regclass(child) IS NULL THEN
            EXECUTE format('CREATE TABLE IF NOT EXISTS %I PARTITION OF event_log FOR VALUES FROM (%L) TO (%L)',
                child, day::timestamp AT TIME ZONE 'UTC', (day+1)::timestamp AT TIME ZONE 'UTC');
        END IF;
    END LOOP;
END $$;
SELECT wither_partitions((now() AT TIME ZONE 'UTC')::date);
