-- Old writers omit the verdict and keep recording PASS.
ALTER TABLE agent_review_pass
    ADD COLUMN verdict TEXT NOT NULL DEFAULT 'PASS' CHECK (verdict IN ('PASS', 'CHANGES')),
    ADD COLUMN reviewer_provider TEXT NOT NULL DEFAULT '',
    ADD COLUMN reviewer_model TEXT NOT NULL DEFAULT '';
