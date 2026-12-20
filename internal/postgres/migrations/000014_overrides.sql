CREATE TABLE hook_overrides (
    project_id text NOT NULL,
    branch text NOT NULL,
    worktree_path text NOT NULL,
    receipt_id text NOT NULL,
    reason text NOT NULL CHECK (octet_length(reason) BETWEEN 1 AND 512),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (project_id, branch, worktree_path, receipt_id),
    FOREIGN KEY (project_id, branch) REFERENCES branches(project_id, name),
    FOREIGN KEY (project_id, receipt_id) REFERENCES failure_receipts(project_id, event_id)
);
CREATE INDEX hook_overrides_expiry ON hook_overrides(expires_at);
