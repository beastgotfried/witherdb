CREATE TABLE code_facts (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project text NOT NULL,
    repository text NOT NULL,
    language text NOT NULL,
    parser_version text NOT NULL,
    content_hash text NOT NULL,
    facts jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project, repository, language, parser_version, content_hash)
);
CREATE INDEX code_facts_gc ON code_facts (created_at, id);

CREATE TABLE code_snapshots (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project text NOT NULL,
    repository text NOT NULL,
    commit_hash text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project, repository, commit_hash)
);
CREATE TABLE code_base_files (
    snapshot_id bigint NOT NULL REFERENCES code_snapshots(id) ON DELETE CASCADE,
    path text NOT NULL,
    fact_id bigint NOT NULL REFERENCES code_facts(id),
    PRIMARY KEY (snapshot_id, path)
);
CREATE INDEX code_base_files_fact ON code_base_files (fact_id);

CREATE TABLE code_worktrees (
    project text NOT NULL,
    root text NOT NULL,
    repository text NOT NULL,
    snapshot_id bigint REFERENCES code_snapshots(id),
    generation bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project, root)
);
CREATE INDEX code_worktrees_snapshot ON code_worktrees (snapshot_id);
CREATE TABLE code_files (
    project text NOT NULL,
    root text NOT NULL,
    path text NOT NULL,
    directory text NOT NULL,
    fact_id bigint REFERENCES code_facts(id),
    overlay boolean NOT NULL,
    deleted boolean NOT NULL,
    PRIMARY KEY (project, root, path),
    FOREIGN KEY (project, root) REFERENCES code_worktrees(project, root) ON DELETE CASCADE,
    CHECK (deleted = (fact_id IS NULL))
);
CREATE INDEX code_files_directory ON code_files (project, root, directory) WHERE NOT deleted;
CREATE INDEX code_files_fact ON code_files (fact_id);
