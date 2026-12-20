CREATE TABLE memory_files (
    project_id text NOT NULL,
    seq bigint NOT NULL,
    path text NOT NULL,
    sha256 text NOT NULL,
    PRIMARY KEY (project_id, path, seq),
    FOREIGN KEY (project_id, seq) REFERENCES memory_versions(project_id, seq) ON DELETE CASCADE
);
CREATE INDEX memory_files_version ON memory_files(project_id, seq);
