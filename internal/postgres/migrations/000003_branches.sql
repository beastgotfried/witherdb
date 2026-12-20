CREATE TABLE workflows (
    project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, name)
);
CREATE TABLE branches (
    project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name text NOT NULL,
    parent text,
    workflow text NOT NULL,
    state text NOT NULL DEFAULT 'ACTIVE' CHECK (state IN ('ACTIVE', 'MERGED', 'DROPPED', 'CANCELLED')),
    fork_seq bigint NOT NULL CHECK (fork_seq >= 0),
    head_seq bigint NOT NULL CHECK (head_seq >= fork_seq),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, name),
    FOREIGN KEY (project_id, parent) REFERENCES branches(project_id, name),
    FOREIGN KEY (project_id, workflow) REFERENCES workflows(project_id, name),
    CHECK ((name = 'main' AND parent IS NULL AND fork_seq = 0) OR (name <> 'main' AND parent IS NOT NULL)),
    CHECK (parent IS NULL OR parent <> name)
);
