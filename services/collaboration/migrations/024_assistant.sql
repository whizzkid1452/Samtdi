CREATE TABLE assistant_daily_requests (
    scope text PRIMARY KEY,
    day date NOT NULL,
    request_count integer NOT NULL CHECK (request_count > 0)
);

CREATE TABLE native_version_summaries (
    project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    commit_oid text NOT NULL,
    summary text CHECK (char_length(summary) BETWEEN 1 AND 72),
    claim text,
    claim_until timestamptz,
    PRIMARY KEY (project_id, commit_oid),
    CHECK ((summary IS NULL AND claim IS NOT NULL AND claim_until IS NOT NULL)
        OR (summary IS NOT NULL AND claim IS NULL AND claim_until IS NULL))
);
