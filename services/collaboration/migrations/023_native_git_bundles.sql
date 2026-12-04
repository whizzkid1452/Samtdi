CREATE TABLE native_git_bundles (
    project_id uuid PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    bundle bytea NOT NULL CHECK (octet_length(bundle) BETWEEN 1 AND 33554432)
);
