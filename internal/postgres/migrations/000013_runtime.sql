ALTER TABLE agent_sessions ADD COLUMN expires_at timestamptz NOT NULL DEFAULT (clock_timestamp() + interval '5 minutes');
CREATE INDEX agent_sessions_expiry ON agent_sessions(expires_at) WHERE ended_at IS NULL;
CREATE INDEX event_log_pre_tool ON event_log(project_id,branch,(payload->>'attempt'),occurred_at DESC) WHERE event_type='pre_tool';
CREATE INDEX agent_sessions_parent ON agent_sessions(project_id, host, run_id) WHERE ended_at IS NULL;
