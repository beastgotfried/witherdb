CREATE TABLE memory_postings (
    project_id text NOT NULL,
    seq bigint NOT NULL,
    term text NOT NULL,
    frequency integer NOT NULL CHECK (frequency > 0),
    PRIMARY KEY (project_id, term, seq),
    FOREIGN KEY (project_id, seq) REFERENCES memory_versions(project_id, seq) ON DELETE CASCADE
);
CREATE INDEX memory_postings_version ON memory_postings(project_id, seq);
