-- A downgrade cannot represent CHANGES or a revocation as a PASS.
UPDATE agent_review_pass SET head_sha = '' WHERE verdict = 'CHANGES';
ALTER TABLE agent_review_pass DROP COLUMN verdict, DROP COLUMN reviewer_provider, DROP COLUMN reviewer_model;
