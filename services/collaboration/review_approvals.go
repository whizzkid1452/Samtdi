package collaboration

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// reviewParticipant is a requested reviewer or anyone who left a review on a merge request.
type reviewParticipant struct {
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	Role      Role   `json:"role"`
	Requested bool   `json:"requested"`
	// State is approved, changes_requested, commented, dismissed or pending.
	State string `json:"state"`
	// Counted is false for the author and for reviewers with read-only access, as on GitHub.
	Counted bool `json:"counted"`
}

type approvalEntry struct {
	AccountID string
	State     string
	Dismissed bool
}

type approvalSummary struct {
	Approvals        int
	ChangesRequested bool
	States           map[string]string
}

func approvalCounts(author string, role Role, account string) bool {
	return account != author && role.canWrite()
}

// summarizeApprovals follows GitHub: each person's latest approve or request-changes review decides their state,
// a plain comment never overrides it, and a dismissed approval leaves the person pending.
func summarizeApprovals(author string, roles map[string]Role, entries []approvalEntry) approvalSummary {
	states := map[string]string{}
	for _, entry := range entries {
		switch entry.State {
		case "approved", "changes_requested":
			if entry.Dismissed {
				states[entry.AccountID] = "dismissed"
			} else {
				states[entry.AccountID] = entry.State
			}
		case "commented":
			if states[entry.AccountID] == "" {
				states[entry.AccountID] = "commented"
			}
		}
	}

	summary := approvalSummary{States: states}
	for account, state := range states {
		if !approvalCounts(author, roles[account], account) {
			continue
		}
		switch state {
		case "approved":
			summary.Approvals++
		case "changes_requested":
			summary.ChangesRequested = true
		}
	}
	return summary
}

func reviewDecision(summary approvalSummary, required int) string {
	switch {
	case summary.ChangesRequested:
		return "changes_requested"
	case summary.Approvals > 0 && summary.Approvals >= required:
		return "approved"
	default:
		return "pending"
	}
}

func requiredApprovals(protection projectProtection) int {
	if !protection.RequireReview {
		return 0
	}
	return protection.RequiredApprovals
}

type reviewQuerier interface {
	rowQuerier
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

type reviewAccount struct {
	name, email string
	role        Role
}

// decorateReviews fills approvals, reviewers, the decision and unresolved comment counts.
func decorateReviews(ctx context.Context, db reviewQuerier, projectID string, reviews []review) (projectProtection, error) {
	protection, err := readProtection(ctx, db, projectID)
	if err != nil || len(reviews) == 0 {
		return protection, err
	}

	ids := make([]string, len(reviews))
	accounts := []string{}
	for i, item := range reviews {
		ids[i] = item.ID
		accounts = append(accounts, item.AuthorID)
	}

	requested := map[string][]string{}
	rows, err := db.Query(ctx, `SELECT review_id::text, account_id::text FROM review_reviewers WHERE review_id = ANY($1::uuid[]) ORDER BY created_at, account_id`, ids)
	if err != nil {
		return protection, err
	}
	for rows.Next() {
		var review, account string
		if err := rows.Scan(&review, &account); err != nil {
			rows.Close()
			return protection, err
		}
		requested[review] = append(requested[review], account)
		accounts = append(accounts, account)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return protection, err
	}

	entries := map[string][]approvalEntry{}
	order := map[string][]string{}
	rows, err = db.Query(ctx, `SELECT review_id::text, account_id::text, state, dismissed FROM review_approvals
 WHERE review_id = ANY($1::uuid[]) ORDER BY created_at, id`, ids)
	if err != nil {
		return protection, err
	}
	for rows.Next() {
		var review string
		var entry approvalEntry
		if err := rows.Scan(&review, &entry.AccountID, &entry.State, &entry.Dismissed); err != nil {
			rows.Close()
			return protection, err
		}
		if len(entries[review]) == 0 || !containsString(order[review], entry.AccountID) {
			order[review] = append(order[review], entry.AccountID)
		}
		entries[review] = append(entries[review], entry)
		accounts = append(accounts, entry.AccountID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return protection, err
	}

	unresolved := map[string]int{}
	rows, err = db.Query(ctx, `SELECT review_id::text, count(*) FROM review_comments WHERE review_id = ANY($1::uuid[]) AND NOT resolved GROUP BY review_id`, ids)
	if err != nil {
		return protection, err
	}
	for rows.Next() {
		var review string
		var count int
		if err := rows.Scan(&review, &count); err != nil {
			rows.Close()
			return protection, err
		}
		unresolved[review] = count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return protection, err
	}

	people := map[string]reviewAccount{}
	rows, err = db.Query(ctx, `SELECT a.id::text, COALESCE(a.display_name,''), a.email, COALESCE(m.role::text,'') FROM accounts a
 LEFT JOIN memberships m ON m.account_id = a.id AND m.project_id = $1 WHERE a.id = ANY($2::uuid[])`, projectID, accounts)
	if err != nil {
		return protection, err
	}
	for rows.Next() {
		var id string
		var person reviewAccount
		if err := rows.Scan(&id, &person.name, &person.email, &person.role); err != nil {
			rows.Close()
			return protection, err
		}
		people[id] = person
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return protection, err
	}

	roles := map[string]Role{}
	for id, person := range people {
		roles[id] = person.role
	}
	required := requiredApprovals(protection)
	for i := range reviews {
		item := &reviews[i]
		author := people[item.AuthorID]
		item.AuthorName, item.AuthorEmail = author.name, author.email
		summary := summarizeApprovals(item.AuthorID, roles, entries[item.ID])
		item.Approvals, item.RequiredApprovals = summary.Approvals, required
		item.Decision = reviewDecision(summary, required)
		item.UnresolvedCount = unresolved[item.ID]

		item.Reviewers = []reviewParticipant{}
		listed := map[string]bool{}
		add := func(account string, wanted bool) {
			if listed[account] || account == item.AuthorID {
				return
			}
			listed[account] = true
			person := people[account]
			state := summary.States[account]
			if state == "" {
				state = "pending"
			}
			item.Reviewers = append(item.Reviewers, reviewParticipant{AccountID: account, Name: person.name, Email: person.email,
				Role: person.role, Requested: wanted, State: state, Counted: approvalCounts(item.AuthorID, person.role, account)})
		}
		for _, account := range requested[item.ID] {
			add(account, true)
		}
		for _, account := range order[item.ID] {
			add(account, false)
		}
	}
	return protection, nil
}

func decorateReview(ctx context.Context, db reviewQuerier, projectID string, target *review) error {
	items := []review{*target}
	_, err := decorateReviews(ctx, db, projectID, items)
	*target = items[0]
	return err
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

type mergeBlocker struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Bypassable blockers may be skipped by an owner when the rules do not bind owners.
	Bypassable bool `json:"bypassable"`
}

type mergeStatus struct {
	CanMerge  bool           `json:"can_merge"`
	CanBypass bool           `json:"can_bypass"`
	Blockers  []mergeBlocker `json:"blockers"`
}

type mergeInput struct {
	Role       Role
	State      string
	Draft      bool
	Conflict   bool
	Protection projectProtection
	Approvals  int
	Changes    bool
	Unresolved int
	Behind     bool
}

// evaluateMerge lists every unmet merge condition in plain Korean, like GitHub's merge box.
func evaluateMerge(input mergeInput) mergeStatus {
	status := mergeStatus{Blockers: []mergeBlocker{}}
	block := func(code, message string, bypassable bool) {
		status.Blockers = append(status.Blockers, mergeBlocker{Code: code, Message: message, Bypassable: bypassable})
	}

	switch input.State {
	case "merged":
		block("merged", "이미 공용 버전에 합쳤어요.", false)
	case "open":
	default:
		block("not_current", "작업 공간이 바뀌었거나 지워졌어요. 새 합치기 요청을 만들어 주세요.", false)
	}
	if !input.Role.canWrite() {
		block("insufficient_role", "검토자는 합칠 수 없어요. 소유자나 편집자에게 부탁해 주세요.", false)
	}
	if input.Draft {
		block("draft", "아직 초안이에요. 준비 완료로 바꾼 뒤 합칠 수 있어요.", false)
	}
	if input.Conflict {
		block("conflict", "공용 버전과 겹친 수정이 있어요. 어엿비에서 해결해 주세요.", false)
	}

	rules := input.Protection
	if rules.RequireReview {
		if missing := rules.RequiredApprovals - input.Approvals; missing > 0 {
			block("approvals_required", "승인이 "+strconv.Itoa(missing)+"명 더 필요해요.", true)
		}
		if input.Changes {
			block("changes_requested", "수정 요청이 남아 있어요.", true)
		}
	}
	if rules.RequireResolved && input.Unresolved > 0 {
		block("unresolved_comments", "해결하지 않은 의견이 "+strconv.Itoa(input.Unresolved)+"개 있어요.", true)
	}
	if rules.RequireUpToDate && input.Behind {
		block("behind", "최신 공용 버전을 먼저 반영해 주세요.", true)
	}

	status.CanMerge = len(status.Blockers) == 0
	if !status.CanMerge && input.Role == Owner && !rules.EnforceAdmins {
		status.CanBypass = true
		for _, blocker := range status.Blockers {
			status.CanBypass = status.CanBypass && blocker.Bypassable
		}
	}
	return status
}

// describeMerge adds approvals, whether the review is behind the shared version and the merge conditions.
func (s *Server) describeMerge(ctx context.Context, db reviewQuerier, view gitView, refs map[string]string, project reviewProject, target *review) error {
	items := []review{*target}
	protection, err := decorateReviews(ctx, db, project.id, items)
	if err != nil {
		return err
	}
	*target = items[0]

	behind := false
	if main := refs[sharedBranch]; main != "" && target.State == "open" {
		included, err := view.isAncestor(ctx, main, target.HeadOID)
		if err != nil {
			return err
		}
		behind = !included
	}
	target.Behind = &behind
	status := evaluateMerge(mergeInput{Role: project.role, State: target.State, Draft: target.Draft, Conflict: target.Validation == "conflict",
		Protection: protection, Approvals: target.Approvals, Changes: target.Decision == "changes_requested",
		Unresolved: target.UnresolvedCount, Behind: behind})
	target.MergeStatus = &status
	return nil
}

type reviewApproval struct {
	ID         string    `json:"id"`
	AccountID  string    `json:"account_id"`
	Name       string    `json:"name"`
	Email      string    `json:"email"`
	State      string    `json:"state"`
	Body       string    `json:"body"`
	HeadCommit string    `json:"head_commit"`
	Dismissed  bool      `json:"dismissed"`
	CreatedAt  time.Time `json:"created_at"`
}

const reviewApprovalColumns = `r.id::text, r.account_id::text, COALESCE(a.display_name,''), a.email, r.state, r.body, r.head_commit, r.dismissed, r.created_at`

func (s *Server) listReviewApprovals(w http.ResponseWriter, r *http.Request, _ Session, project reviewProject) {
	target, err := readReview(r.Context(), s.pool, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "approvals_review", err)
		return
	}
	rows, err := s.pool.Query(r.Context(), `SELECT `+reviewApprovalColumns+` FROM review_approvals r JOIN accounts a ON a.id = r.account_id
 WHERE r.review_id = $1 ORDER BY r.created_at, r.id LIMIT 500`, target.ID)
	if err != nil {
		internal(w, "list_review_approvals", err)
		return
	}
	approvals, err := pgx.CollectRows(rows, pgx.RowToStructByPos[reviewApproval])
	if err != nil {
		internal(w, "read_review_approvals", err)
		return
	}
	writeJSON(w, http.StatusOK, approvals)
}

func (s *Server) createReviewApproval(w http.ResponseWriter, r *http.Request, session Session, project reviewProject) {
	var input struct {
		State string `json:"state"`
		Body  string `json:"body"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	body := strings.TrimSpace(input.Body)
	validState := input.State == "approved" || input.State == "changes_requested" || input.State == "commented"
	if !validState || utf8.RuneCountInString(body) > 4000 || strings.ContainsRune(body, 0) || (input.State != "approved" && body == "") {
		problem(w, http.StatusBadRequest, "invalid_review_approval")
		return
	}

	ctx := r.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		internal(w, "begin_review_approval", err)
		return
	}
	defer tx.Rollback(ctx)
	if err := lockProject(ctx, tx, project.id); err != nil {
		requireRole(w, "", err, false)
		return
	}
	role, err := readRole(ctx, tx, project.id, session.AccountID)
	if !requireRole(w, role, err, role.valid()) {
		return
	}
	target, err := readReview(ctx, tx, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "approval_review", err)
		return
	}
	if target.AuthorID == session.AccountID && input.State != "commented" {
		problem(w, http.StatusForbidden, "own_review")
		return
	}

	view, cleanup, err := s.openReviewView(ctx, tx, project.id)
	if err != nil {
		internal(w, "review_repository", err)
		return
	}
	defer cleanup()
	refs, err := listReviewRefs(ctx, view)
	if err == nil {
		err = s.hydrateReview(ctx, view, refs, &target)
	}
	if err != nil {
		reviewError(w, "approval_review_state", err)
		return
	}
	if target.State != "open" {
		problem(w, http.StatusConflict, "review_not_current")
		return
	}

	var created reviewApproval
	err = tx.QueryRow(ctx, `WITH created AS (
 INSERT INTO review_approvals (review_id,account_id,state,body,head_commit) VALUES ($1,$2,$3,$4,$5) RETURNING *
 ) SELECT `+reviewApprovalColumns+` FROM created r JOIN accounts a ON a.id = r.account_id`,
		target.ID, session.AccountID, input.State, body, target.HeadOID).Scan(&created.ID, &created.AccountID, &created.Name,
		&created.Email, &created.State, &created.Body, &created.HeadCommit, &created.Dismissed, &created.CreatedAt)
	if err != nil {
		internal(w, "insert_review_approval", err)
		return
	}
	if err := appendNotifiedActivity(ctx, tx, project.id, session.AccountID, "review."+input.State, target.ID, map[string]any{
		"title": target.Title, "branch": target.Branch, "author_id": target.AuthorID, "approval_id": created.ID,
	}, []string{target.AuthorID}); err != nil {
		internal(w, "record_review_approval", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		internal(w, "commit_review_approval", err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) markReviewReady(w http.ResponseWriter, r *http.Request, session Session, project reviewProject) {
	if !project.role.canWrite() {
		problem(w, http.StatusForbidden, "insufficient_role")
		return
	}
	ctx := r.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		internal(w, "begin_review_ready", err)
		return
	}
	defer tx.Rollback(ctx)
	target, err := readReview(ctx, tx, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "ready_review", err)
		return
	}
	if target.MergedOID != "" {
		problem(w, http.StatusConflict, "review_not_current")
		return
	}
	result, err := tx.Exec(ctx, `UPDATE reviews SET draft = false WHERE id = $1 AND draft`, target.ID)
	if err != nil {
		internal(w, "mark_review_ready", err)
		return
	}
	if result.RowsAffected() == 1 {
		reviewers, err := requestedReviewers(ctx, tx, target.ID)
		if err == nil {
			err = appendNotifiedActivity(ctx, tx, project.id, session.AccountID, "review.ready", target.ID,
				map[string]any{"title": target.Title, "branch": target.Branch, "author_id": target.AuthorID}, reviewers)
		}
		if err != nil {
			internal(w, "record_review_ready", err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		internal(w, "commit_review_ready", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) resolveReviewComment(w http.ResponseWriter, r *http.Request, session Session, project reviewProject) {
	var input struct {
		Resolved *bool `json:"resolved"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if input.Resolved == nil || !uuidPattern.MatchString(r.PathValue("comment")) {
		problem(w, http.StatusBadRequest, "invalid_review_comment")
		return
	}
	target, err := readReview(r.Context(), s.pool, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "resolve_review", err)
		return
	}
	result, err := s.pool.Exec(r.Context(), `UPDATE review_comments SET resolved = $3 WHERE review_id = $1 AND id = $2 AND ($4 OR author_id = $5)`,
		target.ID, r.PathValue("comment"), *input.Resolved, project.role.canWrite(), session.AccountID)
	if err != nil {
		internal(w, "resolve_review_comment", err)
		return
	}
	if result.RowsAffected() != 1 {
		problem(w, http.StatusNotFound, "review_comment_not_found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// dismissStaleApprovals clears approvals given to an older head when the rules ask for it.
func dismissStaleApprovals(ctx context.Context, tx pgx.Tx, reviewID string, protection projectProtection) error {
	if !protection.DismissStale {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE review_approvals SET dismissed = true WHERE review_id = $1 AND state = 'approved' AND NOT dismissed`, reviewID)
	return err
}

func recordReviewCreated(ctx context.Context, tx pgx.Tx, created review, reviewers []string) error {
	return appendNotifiedActivity(ctx, tx, created.ProjectID, created.AuthorID, "review.created", created.ID, map[string]any{
		"title": created.Title, "branch": created.Branch, "reviewers": reviewers, "draft": created.Draft, "author_id": created.AuthorID,
	}, reviewers)
}

// advanceReviews makes the newest open review of each pushed branch follow the new branch head, as a pull request does.
func advanceReviews(ctx context.Context, tx pgx.Tx, view gitView, projectID string, before, after map[string]string) (map[string]string, error) {
	protection, err := readProtection(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	main := after[sharedBranch]
	advanced := map[string]string{}
	for ref, head := range after {
		if ref == sharedBranch || before[ref] == head {
			continue
		}
		var id, previous string
		err := tx.QueryRow(ctx, `SELECT id::text, head_oid FROM reviews WHERE project_id = $1 AND source_ref = $2
 AND merged_oid IS NULL AND pending_oid IS NULL ORDER BY created_at DESC LIMIT 1`, projectID, ref).Scan(&id, &previous)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && previous == head) {
			continue
		}
		if err != nil {
			return nil, err
		}

		base := main
		if main != "" {
			if ancestor, err := view.read(ctx, 4096, "merge-base", main, head); err == nil && gitOID.MatchString(strings.TrimSpace(string(ancestor))) {
				base = strings.TrimSpace(string(ancestor))
			}
		}
		if base == "" || base == head {
			continue
		}
		if err := moveReviewHead(ctx, tx, view, id, previous, base, head, protection); err != nil {
			if errors.Is(err, errReviewDuplicate) {
				continue
			}
			return nil, err
		}
		advanced[ref] = id
	}
	return advanced, nil
}

var errReviewDuplicate = errors.New("another review already covers this branch head")

// moveReviewHead points a review at a new head, keeps the old head reachable for its comments and dismisses stale approvals.
func moveReviewHead(ctx context.Context, tx pgx.Tx, view gitView, id, previous, base, head string, protection projectProtection) error {
	result, err := tx.Exec(ctx, `UPDATE reviews r SET head_oid = $2, base_oid = $3, validation = 'unchecked' WHERE r.id = $1
 AND NOT EXISTS (SELECT 1 FROM reviews o WHERE o.project_id = r.project_id AND o.source_ref = r.source_ref
 AND o.base_oid = $3 AND o.head_oid = $2 AND o.id <> r.id)`, id, head, base)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return errReviewDuplicate
	}
	pin := "start\nupdate " + reviewRef(id, "history/"+previous) + " " + previous +
		"\nupdate " + reviewRef(id, "base") + " " + base + "\nupdate " + reviewRef(id, "head") + " " + head + "\nprepare\ncommit\n"
	if _, err := view.write(ctx, nil, strings.NewReader(pin), "update-ref", "--stdin"); err != nil {
		return err
	}
	return dismissStaleApprovals(ctx, tx, id, protection)
}
