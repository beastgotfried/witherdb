ALTER TABLE branches ADD COLUMN closed_at timestamptz;
ALTER TABLE branches ADD COLUMN closed_seq bigint;
ALTER TABLE branches ADD CONSTRAINT branches_closed_state CHECK (
    (state = 'ACTIVE' AND closed_at IS NULL AND closed_seq IS NULL) OR
    (state <> 'ACTIVE' AND closed_at IS NOT NULL AND closed_seq >= head_seq)
);
CREATE INDEX branches_retention ON branches(closed_at) WHERE state <> 'ACTIVE';
CREATE INDEX memory_versions_retention ON memory_versions(created_at);
