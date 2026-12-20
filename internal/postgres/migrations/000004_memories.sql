CREATE TABLE memories (
    project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    memory_key text NOT NULL,
    id text NOT NULL,
    PRIMARY KEY (project_id, memory_key),
    UNIQUE (project_id, id)
);
CREATE TABLE memory_versions (
    project_id text NOT NULL,
    seq bigint NOT NULL CHECK (seq > 0),
    branch text NOT NULL,
    memory_key text NOT NULL,
    kind text NOT NULL,
    text text NOT NULL,
    verified boolean NOT NULL,
    files jsonb NOT NULL,
    symbols jsonb NOT NULL,
    source text NOT NULL DEFAULT '',
    document_length integer NOT NULL CHECK (document_length >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, seq),
    FOREIGN KEY (project_id, branch) REFERENCES branches(project_id, name),
    FOREIGN KEY (project_id, memory_key) REFERENCES memories(project_id, memory_key)
);
