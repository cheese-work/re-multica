-- RC-312: a blocker in a status with releases_blockers no longer holds its
-- dependents, the same as a blocker in the done or closed category. Without it
-- a delivered blocker parked in a hand-off status such as merged keeps every
-- dependent waiting until someone closes it by hand.
--
-- The column is nullable on purpose, the same as parks_agent (842): adding it
-- rewrites no rows, and NULL resolves as key = 'merged', so every workspace's
-- merged status releases without a backfill and an explicit FALSE opts out.
--
-- ALTER TABLE needs ACCESS EXCLUSIVE on issue_status, which most issue reads
-- and writes touch. Fail fast and retry on the next run, the same as 842.
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';

ALTER TABLE issue_status ADD COLUMN IF NOT EXISTS releases_blockers BOOLEAN;

-- Same as 746 apart from the releases_blockers clause. The status triggers
-- already re-arm dependents on every blocker status change, so a blocker
-- entering a releasing status arms blockers_done like done does.
CREATE OR REPLACE FUNCTION issue_has_open_blockers(ws uuid, target uuid) RETURNS boolean
LANGUAGE sql STABLE AS $$
 SELECT EXISTS(SELECT 1 FROM effective_issue_blocker b
 JOIN issue i ON i.id=b.blocker_issue_id AND i.workspace_id=b.workspace_id
 WHERE b.workspace_id=ws AND b.issue_id=target
 AND i.status NOT IN ('done','cancelled')
 AND NOT EXISTS(SELECT 1 FROM issue_status s WHERE s.workspace_id=ws AND s.key=i.status
  AND (s.category IN ('done','closed') OR COALESCE(s.releases_blockers, s.key='merged'))))
$$;

-- A wait whose last open blocker already sat in a releasing status saw no
-- status change, so nothing re-armed it. Arm only those: still pending, held
-- by the old done/closed rule, and free under the new one. Consumed waits and
-- waits released before this migration (including ones a parks_agent toggle
-- disarmed on purpose, 842) keep their state.
UPDATE issue_wakeup w SET next_fire_at=clock_timestamp()
WHERE w.system_rule='blockers_done' AND w.enabled AND w.condition_state='' AND w.next_fire_at IS NULL
 AND NOT issue_has_open_blockers(w.workspace_id,w.issue_id)
 AND EXISTS(SELECT 1 FROM effective_issue_blocker b
  JOIN issue i ON i.id=b.blocker_issue_id AND i.workspace_id=b.workspace_id
  WHERE b.workspace_id=w.workspace_id AND b.issue_id=w.issue_id
  AND i.status NOT IN ('done','cancelled')
  AND NOT EXISTS(SELECT 1 FROM issue_status s WHERE s.workspace_id=i.workspace_id AND s.key=i.status AND s.category IN ('done','closed')));
