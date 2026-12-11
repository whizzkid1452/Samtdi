ALTER TABLE reviews ADD COLUMN description text NOT NULL DEFAULT '';
ALTER TABLE reviews ADD COLUMN draft boolean NOT NULL DEFAULT false;
ALTER TABLE review_comments ADD COLUMN resolved boolean NOT NULL DEFAULT false;

CREATE TABLE review_reviewers (
    review_id uuid NOT NULL REFERENCES reviews ON DELETE CASCADE,
    account_id uuid NOT NULL REFERENCES accounts ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (review_id, account_id)
);

CREATE TABLE review_approvals (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    review_id uuid NOT NULL REFERENCES reviews ON DELETE CASCADE,
    account_id uuid NOT NULL REFERENCES accounts,
    state text NOT NULL CHECK (state IN ('approved', 'changes_requested', 'commented')),
    body text NOT NULL DEFAULT '',
    head_commit text NOT NULL CHECK (head_commit ~ '^[0-9a-f]{40}$'),
    dismissed boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX review_approvals_by_review ON review_approvals (review_id, created_at, id);
CREATE INDEX reviews_by_source ON reviews (project_id, source_ref, created_at DESC);
