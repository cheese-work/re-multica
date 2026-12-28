SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '4s';

DROP TRIGGER IF EXISTS trg_sync_comment_search_body ON comment;
DROP FUNCTION IF EXISTS sync_comment_search_body();
DROP TABLE IF EXISTS comment_search_body;
