CREATE INDEX agent_sessions_open_branch ON agent_sessions(project_id, branch) WHERE ended_at IS NULL;
CREATE INDEX agent_sessions_open_event ON agent_sessions(project_id, host, session_id, worktree_path) WHERE ended_at IS NULL;
