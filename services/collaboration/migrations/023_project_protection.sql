CREATE TABLE project_protection (
    project_id uuid PRIMARY KEY REFERENCES projects ON DELETE CASCADE,
    require_review boolean NOT NULL DEFAULT false,
    required_approvals integer NOT NULL DEFAULT 1 CHECK (required_approvals BETWEEN 0 AND 5),
    dismiss_stale boolean NOT NULL DEFAULT true,
    require_resolved boolean NOT NULL DEFAULT false,
    require_up_to_date boolean NOT NULL DEFAULT false,
    enforce_admins boolean NOT NULL DEFAULT false,
    updated_by uuid REFERENCES accounts ON DELETE SET NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Projects created before protection rules existed keep the shared version behind reviews.
-- Projects without a row use the column defaults above.
INSERT INTO project_protection (project_id, require_review, required_approvals)
SELECT id, true, 1 FROM projects
ON CONFLICT (project_id) DO NOTHING;
