-- old-version-safe: Keeps the effective_issue_blocker columns and rows used by e2c7a9ee.
-- Explicit stage checks avoid sibling scans for unstaged issues. The
-- comparison already rejects NULL, so the result still matches 762
-- (MUL-12363). Replacing the view can block readers, so use short
-- timeouts and retry if the replacement cannot acquire the lock.
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';

CREATE OR REPLACE VIEW effective_issue_blocker AS
 SELECT b.workspace_id,b.issue_id,b.blocker_issue_id,'manual'::text AS via
 FROM issue_blocker b
 WHERE NOT EXISTS(SELECT 1 FROM issue i JOIN issue s ON s.workspace_id=i.workspace_id
  AND s.parent_issue_id=i.parent_issue_id AND s.stage<i.stage
  WHERE i.workspace_id=b.workspace_id AND i.id=b.issue_id AND s.id=b.blocker_issue_id
  AND i.stage IS NOT NULL AND s.stage IS NOT NULL)
 UNION ALL
 SELECT i.workspace_id,i.id,s.id,'stage'::text
 FROM issue i JOIN issue s ON s.workspace_id=i.workspace_id
  AND s.parent_issue_id=i.parent_issue_id AND s.stage<i.stage
 WHERE i.parent_issue_id IS NOT NULL AND i.stage IS NOT NULL AND s.stage IS NOT NULL;
