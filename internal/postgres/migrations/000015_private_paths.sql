-- Each pair of referenced keys changes in a single statement for foreign-key checks.
WITH paths AS (
    UPDATE repositories SET path = 'path:' || encode(sha256(convert_to(path,'UTF8')), 'hex')
)
UPDATE projects SET repository_path = 'path:' || encode(sha256(convert_to(repository_path,'UTF8')), 'hex');

UPDATE worktrees SET path = 'path:' || encode(sha256(convert_to(path,'UTF8')), 'hex');
UPDATE agent_sessions SET worktree_path = 'path:' || encode(sha256(convert_to(worktree_path,'UTF8')), 'hex');
UPDATE hook_overrides SET worktree_path = 'path:' || encode(sha256(convert_to(worktree_path,'UTF8')), 'hex');
UPDATE event_log SET worktree_path = 'path:' || encode(sha256(convert_to(worktree_path,'UTF8')), 'hex');
UPDATE protected_events SET worktree_path = 'path:' || encode(sha256(convert_to(worktree_path,'UTF8')), 'hex');

WITH roots AS (
    UPDATE code_worktrees SET root = 'path:' || encode(sha256(convert_to(root,'UTF8')), 'hex'),
                              repository = 'path:' || encode(sha256(convert_to(repository,'UTF8')), 'hex')
)
UPDATE code_files SET root = 'path:' || encode(sha256(convert_to(root,'UTF8')), 'hex');
UPDATE code_snapshots SET repository = 'path:' || encode(sha256(convert_to(repository,'UTF8')), 'hex');
UPDATE code_facts SET repository = 'path:' || encode(sha256(convert_to(repository,'UTF8')), 'hex');
