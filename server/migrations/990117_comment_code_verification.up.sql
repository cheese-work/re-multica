CREATE TABLE comment_code_verification (
    comment_id uuid NOT NULL,
    sha256 text NOT NULL,
    language text NOT NULL,
    host text NOT NULL,
    run_user text NOT NULL,
    author_lab text NOT NULL,
    task_id uuid UNIQUE,
    verdict jsonb,
    PRIMARY KEY (comment_id, sha256, language, host, run_user)
);
