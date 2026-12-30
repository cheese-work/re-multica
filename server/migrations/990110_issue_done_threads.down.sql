SET LOCAL lock_timeout = '2s';

DROP TRIGGER IF EXISTS resolve_agent_threads_on_issue_done ON issue;
DROP FUNCTION IF EXISTS resolve_agent_threads_on_issue_done();
