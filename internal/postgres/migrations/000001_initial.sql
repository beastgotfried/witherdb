-- witherDB Phase 1 migration scaffold.
-- Identity and event tables will be added in the next verified milestone.

CREATE TABLE IF NOT EXISTS schema_migrations (
    version bigint PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
);
