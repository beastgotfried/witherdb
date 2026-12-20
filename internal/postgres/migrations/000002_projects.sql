CREATE TABLE repositories (
    path text PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE projects (
    id text PRIMARY KEY,
    repository_path text NOT NULL REFERENCES repositories(path),
    seq bigint NOT NULL DEFAULT 0 CHECK (seq >= 0),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE worktrees (
    project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    path text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, path)
);
