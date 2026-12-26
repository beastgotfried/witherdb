CREATE TABLE code_revisions (
    project text NOT NULL,
    root text NOT NULL,
    generation bigint NOT NULL,
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    base_commit text NOT NULL,
    partial boolean NOT NULL,
    added integer NOT NULL,
    modified integer NOT NULL,
    removed integer NOT NULL,
    changes jsonb NOT NULL CHECK (jsonb_array_length(changes) <= 64),
    PRIMARY KEY (project,root,generation),
    FOREIGN KEY (project,root) REFERENCES code_worktrees(project,root) ON DELETE CASCADE
);
