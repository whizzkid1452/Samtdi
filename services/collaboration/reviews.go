package collaboration

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type review struct {
	ID                string              `json:"id"`
	ProjectID         string              `json:"project_id"`
	AuthorID          string              `json:"author_id"`
	AuthorName        string              `json:"author_name"`
	AuthorEmail       string              `json:"author_email"`
	Title             string              `json:"title"`
	Description       string              `json:"description"`
	SourceRef         string              `json:"source_ref"`
	Branch            string              `json:"branch"`
	BaseOID           string              `json:"base_oid"`
	HeadOID           string              `json:"head_oid"`
	Validation        string              `json:"validation"`
	PendingOID        string              `json:"-"`
	MergedOID         string              `json:"merged_oid,omitempty"`
	State             string              `json:"state"`
	Draft             bool                `json:"draft"`
	Approvals         int                 `json:"approvals"`
	RequiredApprovals int                 `json:"required_approvals"`
	Decision          string              `json:"decision"`
	Reviewers         []reviewParticipant `json:"reviewers"`
	UnresolvedCount   int                 `json:"unresolved_comments"`
	Behind            *bool               `json:"behind,omitempty"`
	MergeStatus       *mergeStatus        `json:"merge_status,omitempty"`
	CreatedAt         time.Time           `json:"created_at"`
}

const reviewColumns = `id::text, project_id::text, author_id::text, title, description, source_ref, base_oid, head_oid,
 validation, coalesce(pending_oid, ''), coalesce(merged_oid, ''), draft, created_at`

func scanReview(row pgx.Row) (review, error) {
	var result review
	err := row.Scan(&result.ID, &result.ProjectID, &result.AuthorID, &result.Title, &result.Description, &result.SourceRef, &result.BaseOID, &result.HeadOID,
		&result.Validation, &result.PendingOID, &result.MergedOID, &result.Draft, &result.CreatedAt)
	result.Branch = strings.TrimPrefix(result.SourceRef, "refs/heads/")
	result.Reviewers = []reviewParticipant{}
	return result, err
}

type reviewProject struct {
	id   string
	role Role
}

type reviewProjectHandler func(http.ResponseWriter, *http.Request, Session, reviewProject)

func (s *Server) withReviewProject(handler reviewProjectHandler) http.HandlerFunc {
	return s.withSession(func(w http.ResponseWriter, r *http.Request, session Session) {
		projectID := r.PathValue("project")
		role, err := readRole(r.Context(), s.pool, projectID, session.AccountID)
		if !requireRole(w, role, err, role.valid()) {
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), receiveValidationTimeout)
		defer cancel()
		deadline, _ := ctx.Deadline()
		response := http.NewResponseController(w)
		_ = response.SetReadDeadline(deadline)
		_ = response.SetWriteDeadline(deadline)

		handler(w, r.WithContext(ctx), session, reviewProject{id: projectID, role: role})
	})
}

func (s *Server) openReviewView(ctx context.Context, db rowQuerier, projectID string) (gitView, func(), error) {
	repositories, folder, cleanup, err := s.openNativeRepository(ctx, db, projectID)
	return gitView{repositories: repositories, directory: folder}, cleanup, err
}

func (s *Server) withReviewReadSlot(handler reviewProjectHandler) http.HandlerFunc {
	return s.withReviewProject(func(w http.ResponseWriter, r *http.Request, session Session, project reviewProject) {
		select {
		case s.git.slots <- struct{}{}:
			defer func() { <-s.git.slots }()
		default:
			problem(w, http.StatusServiceUnavailable, "git_busy")
			return
		}

		handler(w, r, session, project)
	})
}

func (s *Server) reviewRoutes() {
	prefix := "/v1/projects/{project}/reviews"
	detail := prefix + "/{review}"
	s.mux.HandleFunc("GET "+prefix, s.withReviewReadSlot(s.listReviews))
	s.mux.HandleFunc("POST "+prefix, s.withReviewProject(s.createReview))
	s.mux.HandleFunc("GET "+detail, s.withReviewReadSlot(s.getReview))
	s.mux.HandleFunc("GET "+detail+"/diff", s.withReviewReadSlot(s.reviewDiff))
	s.mux.HandleFunc("GET "+detail+"/comments", s.withReviewProject(s.listReviewComments))
	s.mux.HandleFunc("POST "+detail+"/comments", s.withReviewProject(s.createReviewComment))
	s.mux.HandleFunc("POST "+detail+"/validate", s.withReviewReadSlot(s.validateReview))
	s.mux.HandleFunc("POST "+detail+"/merge", s.withReviewProject(s.mergeReview))
	s.mux.HandleFunc("GET "+detail+"/approvals", s.withReviewProject(s.listReviewApprovals))
	s.mux.HandleFunc("POST "+detail+"/approvals", s.withReviewReadSlot(s.createReviewApproval))
	s.mux.HandleFunc("POST "+detail+"/ready", s.withReviewProject(s.markReviewReady))
	s.mux.HandleFunc("POST "+detail+"/update-branch", s.withReviewProject(s.updateReviewBranch))
	s.mux.HandleFunc("POST "+detail+"/comments/{comment}/resolve", s.withReviewProject(s.resolveReviewComment))
}

func readReview(ctx context.Context, db rowQuerier, projectID, id string) (review, error) {
	if !uuidPattern.MatchString(id) {
		return review{}, pgx.ErrNoRows
	}
	return scanReview(db.QueryRow(ctx, `SELECT `+reviewColumns+` FROM reviews WHERE project_id = $1 AND id = $2`, projectID, id))
}

func reviewError(w http.ResponseWriter, operation string, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, http.StatusNotFound, "review_not_found")
		return
	}

	var rejected receiveRejection
	if errors.As(err, &rejected) {
		problem(w, http.StatusConflict, string(rejected))
		return
	}

	internal(w, operation, err)
}

func listReviewRefs(ctx context.Context, view gitView) (map[string]string, error) {
	raw, err := view.read(ctx, 4<<20, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/")
	if err != nil {
		return nil, err
	}

	refs := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		name, oid, ok := strings.Cut(line, " ")
		if ok && gitOID.MatchString(oid) {
			refs[name] = oid
		}
	}

	return refs, nil
}

func (s *Server) hydrateReview(ctx context.Context, view gitView, refs map[string]string, result *review) error {
	target := refs[sharedBranch]
	if result.MergedOID == "" && result.PendingOID != "" && target != "" {
		ancestor, err := view.isAncestor(ctx, result.PendingOID, target)
		if err != nil {
			return err
		}
		if ancestor {
			_, err := s.pool.Exec(ctx, `UPDATE reviews SET merged_oid = $2 WHERE id = $1 AND pending_oid = $2`, result.ID, result.PendingOID)
			if err != nil {
				return err
			}
			result.MergedOID = result.PendingOID
		}
	}

	// A review follows its branch: pushes advance it, so only a moved or deleted branch that was not followed is stale.
	// The shared version moving on does not make a review stale; it only puts the review behind.
	switch {
	case result.MergedOID != "":
		result.State = "merged"
	case refs[result.SourceRef] != result.HeadOID:
		result.State = "stale"
	default:
		result.State = "open"
	}

	return nil
}

func (view gitView) isAncestor(ctx context.Context, older, newer string) (bool, error) {
	cmd := gitCommand(ctx, view.repositories.git, view.directory, "merge-base", "--is-ancestor", older, newer)
	err := cmd.Run()
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

func (s *Server) listReviews(w http.ResponseWriter, r *http.Request, _ Session, project reviewProject) {
	ctx := r.Context()
	rows, err := s.pool.Query(ctx, `SELECT `+reviewColumns+` FROM reviews WHERE project_id = $1 ORDER BY created_at DESC, id DESC LIMIT 100`, project.id)
	if err != nil {
		internal(w, "list_reviews", err)
		return
	}

	reviews, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (review, error) { return scanReview(row) })
	if err != nil {
		internal(w, "read_reviews", err)
		return
	}

	// Read review rows first so the restored bundle contains every pin they reference.
	view, cleanup, err := s.openReviewView(ctx, s.pool, project.id)
	if err != nil {
		internal(w, "review_repository", err)
		return
	}
	defer cleanup()

	refs, err := listReviewRefs(ctx, view)
	if err != nil {
		internal(w, "review_refs", err)
		return
	}

	for i := range reviews {
		if err := s.hydrateReview(ctx, view, refs, &reviews[i]); err != nil {
			internal(w, "review_state", err)
			return
		}
	}
	if _, err := decorateReviews(ctx, s.pool, project.id, reviews); err != nil {
		internal(w, "review_approvals", err)
		return
	}

	writeJSON(w, http.StatusOK, reviews)
}

func (s *Server) getReview(w http.ResponseWriter, r *http.Request, _ Session, project reviewProject) {
	ctx := r.Context()
	result, err := readReview(ctx, s.pool, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "read_review", err)
		return
	}

	view, cleanup, err := s.openReviewView(ctx, s.pool, project.id)
	if err != nil {
		internal(w, "review_repository", err)
		return
	}
	defer cleanup()

	refs, err := listReviewRefs(ctx, view)
	if err == nil {
		err = s.hydrateReview(ctx, view, refs, &result)
	}
	if err == nil {
		err = s.describeMerge(ctx, s.pool, view, refs, project, &result)
	}
	if err != nil {
		reviewError(w, "review_state", err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func (s *Server) createReview(w http.ResponseWriter, r *http.Request, session Session, project reviewProject) {
	if !project.role.canWrite() {
		problem(w, http.StatusForbidden, "insufficient_role")
		return
	}

	var input struct {
		Title        string   `json:"title"`
		SourceBranch string   `json:"source_branch"`
		Description  string   `json:"description"`
		Reviewers    []string `json:"reviewers"`
		Draft        bool     `json:"draft"`
	}
	if !readJSON(w, r, &input) {
		return
	}

	title := strings.TrimSpace(input.Title)
	description := strings.TrimSpace(input.Description)
	source := "refs/heads/" + input.SourceBranch
	if title == "" || utf8.RuneCountInString(title) > 160 || strings.IndexFunc(title, unicode.IsControl) >= 0 ||
		len(input.SourceBranch) == 0 || len(input.SourceBranch) > 256 || source == sharedBranch ||
		utf8.RuneCountInString(description) > 4000 || strings.ContainsRune(description, 0) || len(input.Reviewers) > 10 {
		problem(w, http.StatusBadRequest, "invalid_review")
		return
	}
	reviewers := make([]string, 0, len(input.Reviewers))
	seen := map[string]bool{}
	for _, id := range input.Reviewers {
		if !uuidPattern.MatchString(id) || id == session.AccountID {
			problem(w, http.StatusBadRequest, "invalid_review_reviewers")
			return
		}
		if !seen[id] {
			seen[id] = true
			reviewers = append(reviewers, id)
		}
	}

	ctx := r.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		internal(w, "begin_review", err)
		return
	}
	defer tx.Rollback(ctx)
	if err := lockProject(ctx, tx, project.id); err != nil {
		requireRole(w, "", err, false)
		return
	}
	role, err := readRole(ctx, tx, project.id, session.AccountID)
	if !requireRole(w, role, err, role.canWrite()) {
		return
	}
	if s.git.durable && !requireActiveProject(w, ctx, tx, project.id) {
		return
	}
	if len(reviewers) > 0 {
		var members int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM memberships WHERE project_id = $1 AND account_id = ANY($2::uuid[])`,
			project.id, reviewers).Scan(&members); err != nil {
			internal(w, "read_review_reviewers", err)
			return
		}
		if members != len(reviewers) {
			problem(w, http.StatusBadRequest, "invalid_review_reviewers")
			return
		}
	}

	view, cleanup, err := s.openReviewView(ctx, tx, project.id)
	if err != nil {
		internal(w, "review_repository", err)
		return
	}
	defer cleanup()

	refs, err := listReviewRefs(ctx, view)
	if err != nil {
		internal(w, "read_review_refs", err)
		return
	}
	base, head := refs[sharedBranch], refs[source]
	if base == "" || head == "" || base == head {
		problem(w, http.StatusConflict, "review_branches_unavailable")
		return
	}
	alreadyIncluded, err := view.isAncestor(ctx, head, base)
	if err != nil {
		internal(w, "review_ancestry", err)
		return
	}
	if alreadyIncluded {
		problem(w, http.StatusConflict, "review_already_included")
		return
	}

	// Like a pull request, a branch has at most one open review: asking again returns it.
	existing, err := scanReview(tx.QueryRow(ctx, `SELECT `+reviewColumns+` FROM reviews WHERE project_id = $1 AND source_ref = $2
 AND head_oid = $3 AND merged_oid IS NULL AND pending_oid IS NULL ORDER BY created_at DESC LIMIT 1`, project.id, source, head))
	if err == nil {
		existing.State = "open"
		if err := decorateReview(ctx, tx, project.id, &existing); err != nil {
			internal(w, "review_approvals", err)
			return
		}
		writeJSON(w, http.StatusOK, existing)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		internal(w, "read_open_review", err)
		return
	}

	// Diffs compare against the common ancestor so a newer shared version does not show up as a reverse change.
	diffBase := base
	if ancestor, err := view.read(ctx, 4096, "merge-base", base, head); err == nil && gitOID.MatchString(strings.TrimSpace(string(ancestor))) {
		diffBase = strings.TrimSpace(string(ancestor))
	}

	created, err := scanReview(tx.QueryRow(ctx, `INSERT INTO reviews (project_id,author_id,title,source_ref,base_oid,head_oid,description,draft)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT (project_id,source_ref,base_oid,head_oid) DO UPDATE SET title = reviews.title
 RETURNING `+reviewColumns, project.id, session.AccountID, title, source, diffBase, head, description, input.Draft))
	if err != nil {
		internal(w, "insert_review", err)
		return
	}
	if len(reviewers) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO review_reviewers (review_id,account_id,created_at)
 SELECT $1, id, now() + ord * interval '1 microsecond' FROM unnest($2::uuid[]) WITH ORDINALITY AS requested(id, ord) ON CONFLICT DO NOTHING`,
			created.ID, reviewers); err != nil {
			internal(w, "insert_review_reviewers", err)
			return
		}
	}
	pin := "start\nverify " + sharedBranch + " " + base + "\nverify " + source + " " + head +
		"\nupdate " + reviewRef(created.ID, "base") + " " + diffBase + "\nupdate " + reviewRef(created.ID, "head") + " " + head + "\nprepare\ncommit\n"
	if _, err := view.write(ctx, nil, strings.NewReader(pin), "update-ref", "--stdin"); err != nil {
		problem(w, http.StatusConflict, "review_ref_changed")
		return
	}
	if err := recordReviewCreated(ctx, tx, created, reviewers); err != nil {
		internal(w, "record_review_created", err)
		return
	}
	if s.git.durable {
		if err := writeNativeBundle(ctx, tx, view.repositories, view.directory, project.id); err != nil {
			writeWebError(w, "persist_review_refs", err)
			return
		}
	}
	created.State = "open"
	if err := decorateReview(ctx, tx, project.id, &created); err != nil {
		internal(w, "review_approvals", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		internal(w, "commit_review", err)
		return
	}

	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) reviewDiff(w http.ResponseWriter, r *http.Request, _ Session, project reviewProject) {
	ctx := r.Context()
	target, err := readReview(ctx, s.pool, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "diff_review", err)
		return
	}

	view, cleanup, err := s.openReviewView(ctx, s.pool, project.id)
	if err != nil {
		internal(w, "review_repository", err)
		return
	}
	defer cleanup()

	base, head, err := reviewDocuments(ctx, view, target.BaseOID, target.HeadOID)
	if err != nil {
		reviewError(w, "read_diff_documents", err)
		return
	}
	diff, err := s.projectTool.MusicDiff(ctx, base, head)
	if err != nil || !diff.OK {
		problem(w, http.StatusConflict, "review_diff_unavailable")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"base_oid": target.BaseOID, "head_oid": target.HeadOID, "diff": diff})
}

type reviewComment struct {
	ID            string    `json:"id"`
	AuthorID      string    `json:"author_id"`
	CommitOID     string    `json:"commit_oid"`
	Body          string    `json:"body"`
	PositionTicks *int64    `json:"position_ticks"`
	PositionMS    *int64    `json:"position_ms"`
	Resolved      bool      `json:"resolved"`
	CreatedAt     time.Time `json:"created_at"`
}

func scanReviewComment(row pgx.Row) (reviewComment, error) {
	var result reviewComment
	err := row.Scan(&result.ID, &result.AuthorID, &result.CommitOID, &result.Body, &result.PositionTicks, &result.PositionMS, &result.Resolved, &result.CreatedAt)
	return result, err
}

func (s *Server) listReviewComments(w http.ResponseWriter, r *http.Request, _ Session, project reviewProject) {
	target, err := readReview(r.Context(), s.pool, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "comments_review", err)
		return
	}

	rows, err := s.pool.Query(r.Context(), `SELECT id::text,author_id::text,commit_oid,body,position_ticks,position_ms,resolved,created_at
 FROM review_comments WHERE review_id = $1 ORDER BY created_at DESC,id DESC LIMIT 200`, target.ID)
	if err != nil {
		internal(w, "list_review_comments", err)
		return
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reviewComment, error) { return scanReviewComment(row) })
	if err != nil {
		internal(w, "read_review_comments", err)
		return
	}

	writeJSON(w, http.StatusOK, comments)
}

func (s *Server) createReviewComment(w http.ResponseWriter, r *http.Request, session Session, project reviewProject) {
	var input struct {
		CommitOID     string `json:"commit_oid"`
		Body          string `json:"body"`
		PositionTicks *int64 `json:"position_ticks"`
		PositionMS    *int64 `json:"position_ms"`
	}
	if !readJSON(w, r, &input) {
		return
	}

	target, err := readReview(r.Context(), s.pool, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "comment_review", err)
		return
	}
	body := strings.TrimSpace(input.Body)
	invalidPosition := (input.PositionTicks != nil && *input.PositionTicks < 0) ||
		(input.PositionMS != nil && *input.PositionMS < 0) || (input.PositionTicks != nil && input.PositionMS != nil)
	if (input.CommitOID != target.BaseOID && input.CommitOID != target.HeadOID) || body == "" ||
		utf8.RuneCountInString(body) > 4000 || strings.ContainsRune(body, 0) || invalidPosition {
		problem(w, http.StatusBadRequest, "invalid_review_comment")
		return
	}

	comment, err := scanReviewComment(s.pool.QueryRow(r.Context(), `INSERT INTO review_comments (review_id,author_id,commit_oid,body,position_ticks,position_ms)
 SELECT $1,$2,$3,$4,$5,$6 FROM memberships WHERE project_id = $7 AND account_id = $2
 RETURNING id::text,author_id::text,commit_oid,body,position_ticks,position_ms,resolved,created_at`, target.ID, session.AccountID, input.CommitOID, body, input.PositionTicks, input.PositionMS, project.id))
	if err != nil {
		reviewError(w, "insert_review_comment", err)
		return
	}

	writeJSON(w, http.StatusCreated, comment)
}
