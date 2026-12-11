package collaboration

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// projectProtection mirrors GitHub branch protection for the shared version (main).
// Deleting or force-updating main and song file validation are always enforced and are not part of these settings.
type projectProtection struct {
	RequireReview     bool       `json:"require_review"`
	RequiredApprovals int        `json:"required_approvals"`
	DismissStale      bool       `json:"dismiss_stale"`
	RequireResolved   bool       `json:"require_resolved"`
	RequireUpToDate   bool       `json:"require_up_to_date"`
	EnforceAdmins     bool       `json:"enforce_admins"`
	UpdatedBy         string     `json:"updated_by,omitempty"`
	UpdatedAt         *time.Time `json:"updated_at,omitempty"`
}

// defaultProtection applies to projects without a stored row, which are projects created after protection rules shipped.
func defaultProtection() projectProtection {
	return projectProtection{RequiredApprovals: 1, DismissStale: true}
}

// rules drops the audit fields so two settings can be compared.
func (p projectProtection) rules() projectProtection {
	p.UpdatedBy, p.UpdatedAt = "", nil
	return p
}

func readProtection(ctx context.Context, db rowQuerier, projectID string) (projectProtection, error) {
	result := defaultProtection()
	var updatedBy string
	var updatedAt *time.Time
	err := db.QueryRow(ctx, `SELECT require_review,required_approvals,dismiss_stale,require_resolved,require_up_to_date,enforce_admins,
 COALESCE(updated_by::text,''),updated_at FROM project_protection WHERE project_id=$1`, projectID).Scan(
		&result.RequireReview, &result.RequiredApprovals, &result.DismissStale, &result.RequireResolved,
		&result.RequireUpToDate, &result.EnforceAdmins, &updatedBy, &updatedAt)
	if err == pgx.ErrNoRows {
		return defaultProtection(), nil
	}
	result.UpdatedBy, result.UpdatedAt = updatedBy, updatedAt
	return result, err
}

// mainUpdateRejection decides whether a member may move the shared version directly with a push.
// It returns an empty string when the update is allowed.
func mainUpdateRejection(role Role, protection projectProtection) string {
	switch {
	case !role.canWrite():
		return "shared_branch_protected"
	case !protection.RequireReview:
		return ""
	case role == Owner && !protection.EnforceAdmins:
		return ""
	default:
		return "protected_branch"
	}
}

func (s *Server) protectionRoutes() {
	s.mux.HandleFunc("GET /v1/projects/{project}/protection", s.withSession(s.getProtection))
	s.mux.HandleFunc("PUT /v1/projects/{project}/protection", s.withSession(s.putProtection))
}

func (s *Server) getProtection(w http.ResponseWriter, r *http.Request, session Session) {
	if !s.webRead(w, r, session) {
		return
	}
	result, err := readProtection(r.Context(), s.pool, r.PathValue("project"))
	if err != nil {
		internal(w, "read_protection", err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) putProtection(w http.ResponseWriter, r *http.Request, session Session) {
	var input struct {
		RequireReview     *bool `json:"require_review"`
		RequiredApprovals *int  `json:"required_approvals"`
		DismissStale      *bool `json:"dismiss_stale"`
		RequireResolved   *bool `json:"require_resolved"`
		RequireUpToDate   *bool `json:"require_up_to_date"`
		EnforceAdmins     *bool `json:"enforce_admins"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if input.RequireReview == nil || input.RequiredApprovals == nil || input.DismissStale == nil || input.RequireResolved == nil ||
		input.RequireUpToDate == nil || input.EnforceAdmins == nil || *input.RequiredApprovals < 0 || *input.RequiredApprovals > 5 {
		problem(w, http.StatusBadRequest, "invalid_protection")
		return
	}

	projectID := r.PathValue("project")
	s.webWrite(w, r, session, Owner, false, http.StatusOK, func(ctx context.Context, tx pgx.Tx, _ Role) (any, error) {
		previous, err := readProtection(ctx, tx, projectID)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO project_protection (project_id,require_review,required_approvals,dismiss_stale,require_resolved,
 require_up_to_date,enforce_admins,updated_by,updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,now())
 ON CONFLICT (project_id) DO UPDATE SET require_review=EXCLUDED.require_review,required_approvals=EXCLUDED.required_approvals,
 dismiss_stale=EXCLUDED.dismiss_stale,require_resolved=EXCLUDED.require_resolved,require_up_to_date=EXCLUDED.require_up_to_date,
 enforce_admins=EXCLUDED.enforce_admins,updated_by=EXCLUDED.updated_by,updated_at=now()`, projectID, *input.RequireReview,
			*input.RequiredApprovals, *input.DismissStale, *input.RequireResolved, *input.RequireUpToDate, *input.EnforceAdmins, session.AccountID)
		if err != nil {
			return nil, err
		}
		next, err := readProtection(ctx, tx, projectID)
		if err != nil {
			return nil, err
		}
		if previous.rules() != next.rules() {
			if err := appendWebActivity(ctx, tx, projectID, session.AccountID, "protection.changed", projectID, map[string]any{
				"require_review": next.RequireReview, "required_approvals": next.RequiredApprovals, "dismiss_stale": next.DismissStale,
				"require_resolved": next.RequireResolved, "require_up_to_date": next.RequireUpToDate, "enforce_admins": next.EnforceAdmins,
			}); err != nil {
				return nil, err
			}
		}
		return next, nil
	})
}
