CREATE TABLE memory_symbols (
    project_id text NOT NULL,
    seq bigint NOT NULL,
    symbol text NOT NULL,
    PRIMARY KEY (project_id, symbol, seq),
    FOREIGN KEY (project_id, seq) REFERENCES memory_versions(project_id, seq) ON DELETE CASCADE
);
CREATE INDEX memory_symbols_version ON memory_symbols(project_id, seq);
