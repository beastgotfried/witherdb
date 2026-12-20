CREATE INDEX memory_versions_visibility ON memory_versions(project_id, branch, memory_key, seq DESC) INCLUDE (document_length);
CREATE INDEX memory_versions_source ON memory_versions(project_id, source) WHERE source <> '';
CREATE INDEX branches_parent ON branches(project_id, parent);
