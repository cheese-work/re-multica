SET LOCAL lock_timeout = '2s';

ALTER TABLE personal_access_token DROP COLUMN cancelled_run_times;
