package collaboration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func reviewDocuments(ctx context.Context, view gitView, base, head string) ([]byte, []byte, error) {
	read := func(oid string) ([]byte, error) {
		if !gitOID.MatchString(oid) || oid == zeroCommit {
			return nil, receiveRejection("invalid_review_commit")
		}
		return view.read(ctx, projectDocumentLimit, "cat-file", "blob", oid+":project.json")
	}
	left, err := read(base)
	if err != nil {
		return nil, nil, err
	}
	right, err := read(head)
	return left, right, err
}

type reviewMergeInputs struct {
	ancestorOID string
	result      ToolResult
}

func (s *Server) mergeInputs(ctx context.Context, view gitView, target review, resolutions []byte) (reviewMergeInputs, error) {
	output, err := view.read(ctx, 4096, "merge-base", "--all", target.BaseOID, target.HeadOID)
	if err != nil {
		return reviewMergeInputs{}, receiveRejection("review_ancestor_unavailable")
	}
	ancestors := strings.Fields(string(output))
	if len(ancestors) != 1 || !gitOID.MatchString(ancestors[0]) {
		return reviewMergeInputs{}, receiveRejection("review_ancestor_ambiguous")
	}

	ancestor, err := view.read(ctx, projectDocumentLimit, "cat-file", "blob", ancestors[0]+":project.json")
	if err != nil {
		return reviewMergeInputs{}, err
	}
	base, head, err := reviewDocuments(ctx, view, target.BaseOID, target.HeadOID)
	if err != nil {
		return reviewMergeInputs{}, err
	}

	result, err := s.projectTool.Merge(ctx, ancestor, base, head, resolutions)
	return reviewMergeInputs{ancestorOID: ancestors[0], result: result}, err
}

func reviewResolutions(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mergeResolutionLimit))
	if err != nil {
		problem(w, http.StatusBadRequest, "invalid_resolutions")
		return nil, false
	}

	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, true
	}
	return raw, true
}

func (s *Server) validateReview(w http.ResponseWriter, r *http.Request, _ Session, project reviewProject) {
	if !project.role.canWrite() {
		problem(w, http.StatusForbidden, "insufficient_role")
		return
	}
	resolutions, ok := reviewResolutions(w, r)
	if !ok {
		return
	}

	ctx := r.Context()
	target, err := readReview(ctx, s.pool, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "validate_review", err)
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
		err = s.hydrateReview(ctx, view, refs, &target)
	}
	if err != nil {
		reviewError(w, "validate_review_state", err)
		return
	}
	if target.State != "open" {
		problem(w, http.StatusConflict, "review_not_current")
		return
	}

	prepared, err := s.mergeInputs(ctx, view, target, resolutions)
	if err != nil {
		reviewError(w, "review_validation", err)
		return
	}
	status := "conflict"
	if prepared.result.OK {
		status = "clean"
	}

	var envelope struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(prepared.result.Document, &envelope); err != nil {
		internal(w, "review_validation_result", err)
		return
	}
	if envelope.Code == "invalid_resolution" {
		problem(w, http.StatusBadRequest, "invalid_resolutions")
		return
	}

	if _, err := s.pool.Exec(ctx, `UPDATE reviews SET validation = $2 WHERE id = $1 AND merged_oid IS NULL`, target.ID, status); err != nil {
		internal(w, "record_review_validation", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"validation": status, "ancestor_oid": prepared.ancestorOID, "merge": prepared.result})
}

func (s *Server) mergeReview(w http.ResponseWriter, r *http.Request, session Session, project reviewProject) {
	if !project.role.canWrite() {
		problem(w, http.StatusForbidden, "insufficient_role")
		return
	}
	resolutions, ok := reviewResolutions(w, r)
	if !ok {
		return
	}

	select {
	case s.receive.slots <- struct{}{}:
		defer func() { <-s.receive.slots }()
	default:
		problem(w, http.StatusServiceUnavailable, "receive_busy")
		return
	}

	ctx := r.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		internal(w, "begin_review_merge", err)
		return
	}
	defer tx.Rollback(ctx)
	if err := lockProject(ctx, tx, project.id); err != nil {
		requireRole(w, "", err, false)
		return
	}

	var role Role
	err = tx.QueryRow(ctx, `SELECT m.role FROM memberships m JOIN sessions s ON s.account_id = m.account_id
 WHERE m.project_id = $1 AND m.account_id = $2 AND s.token_hash = $3 AND s.expires_at > now() FOR SHARE OF s`,
		project.id, session.AccountID, session.tokenHash).Scan(&role)
	if !requireRole(w, role, err, role.canWrite()) {
		return
	}
	project.role = role
	if s.git.durable && !requireActiveProject(w, ctx, tx, project.id) {
		return
	}

	view, cleanup, err := s.openReviewView(ctx, tx, project.id)
	if err != nil {
		internal(w, "review_repository", err)
		return
	}
	defer cleanup()

	target, err := readReview(ctx, tx, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "merge_review", err)
		return
	}
	refs, err := listReviewRefs(ctx, view)
	if err == nil {
		err = s.hydrateReview(ctx, view, refs, &target)
	}
	if err != nil {
		reviewError(w, "merge_review_state", err)
		return
	}
	if target.State == "merged" {
		writeJSON(w, http.StatusOK, target)
		return
	}
	if target.State != "open" {
		problem(w, http.StatusConflict, "review_not_current")
		return
	}
	if err := s.describeMerge(ctx, tx, view, refs, project, &target); err != nil {
		reviewError(w, "merge_review_rules", err)
		return
	}
	bypass := r.URL.Query().Get("bypass") == "true"
	if !target.MergeStatus.CanMerge && !(bypass && target.MergeStatus.CanBypass) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "merge_blocked", "merge_status": target.MergeStatus})
		return
	}

	// Like a pull request, the review merges into the shared version as it is now, not as it was when the review opened.
	merging := target
	merging.BaseOID = refs[sharedBranch]
	if merging.BaseOID == "" {
		problem(w, http.StatusConflict, "initialize_shared_branch_first")
		return
	}
	prepared, err := s.mergeInputs(ctx, view, merging, resolutions)
	if err != nil {
		reviewError(w, "prepare_review_merge", err)
		return
	}
	if !prepared.result.OK {
		var envelope struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(prepared.result.Document, &envelope); err != nil {
			internal(w, "prepare_review_result", err)
			return
		}
		if envelope.Code == "invalid_resolution" {
			problem(w, http.StatusBadRequest, "invalid_resolutions")
			return
		}
		if _, err := s.pool.Exec(ctx, `UPDATE reviews SET validation = 'conflict' WHERE id = $1 AND merged_oid IS NULL`, target.ID); err != nil {
			internal(w, "record_review_conflict", err)
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": "review_conflict", "merge": prepared.result})
		return
	}

	var song string
	if err := tx.QueryRow(ctx, `SELECT coalesce(song_id,'') FROM projects WHERE id = $1`, project.id).Scan(&song); err != nil {
		internal(w, "review_song_id", err)
		return
	}
	if song == "" {
		problem(w, http.StatusConflict, "initialize_shared_branch_first")
		return
	}

	commit, err := s.prepareReviewCommit(ctx, view, merging, prepared, session.Email, target.Title, merging.BaseOID, target.HeadOID)
	if err != nil {
		reviewError(w, "prepare_review_commit", err)
		return
	}
	validated, err := s.validateVersionTree(ctx, view, project.id, commit, make(map[lfsObject]bool))
	if err != nil {
		reviewError(w, "verify_review_candidate", err)
		return
	}
	if validated.ProjectID != song {
		problem(w, http.StatusConflict, "project_identity_mismatch")
		return
	}

	if !s.git.durable {
		// Filesystem repositories can advance before PostgreSQL records the result.
		if _, err := view.write(ctx, nil, nil, "update-ref", reviewRef(target.ID, "attempts/"+commit), commit); err != nil {
			internal(w, "pin_review_merge_intent", err)
			return
		}
		if _, err := s.pool.Exec(ctx, `UPDATE reviews SET pending_oid = $2, validation = 'clean' WHERE id = $1`, target.ID, commit); err != nil {
			internal(w, "persist_review_merge_intent", err)
			return
		}
	}

	transaction := "start\nverify " + target.SourceRef + " " + target.HeadOID + "\nupdate " + sharedBranch + " " + commit + " " + merging.BaseOID +
		"\nupdate " + reviewRef(target.ID, "merge") + " " + commit + "\nprepare\ncommit\n"
	if _, err := view.write(ctx, nil, strings.NewReader(transaction), "update-ref", "--stdin"); err != nil {
		problem(w, http.StatusConflict, "review_ref_changed")
		return
	}

	if s.git.durable {
		if err := writeNativeBundle(ctx, tx, view.repositories, view.directory, project.id); err != nil {
			writeWebError(w, "persist_review_merge", err)
			return
		}
	}

	if _, err := tx.Exec(ctx, `UPDATE reviews SET pending_oid = $2, merged_oid = $2, validation = 'clean' WHERE id = $1`, target.ID, commit); err != nil {
		internal(w, "record_review_merge", err)
		return
	}
	if err := appendNotifiedActivity(ctx, tx, project.id, session.AccountID, "review.merged", target.ID, map[string]any{
		"title": target.Title, "branch": target.Branch, "author_id": target.AuthorID, "merged_oid": commit,
		"bypassed": !target.MergeStatus.CanMerge,
	}, []string{target.AuthorID}); err != nil {
		internal(w, "record_review_merge_activity", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		internal(w, "commit_review_merge", err)
		return
	}

	target.State, target.MergedOID, target.Validation = "merged", commit, "clean"
	target.MergeStatus, target.Behind = nil, nil
	writeJSON(w, http.StatusOK, target)
}

const reviewRefNamespace = "refs/ayotbi/reviews/"

func reviewRef(id, kind string) string {
	return reviewRefNamespace + id + "/" + kind
}

func (view gitView) write(ctx context.Context, environment []string, input io.Reader, args ...string) ([]byte, error) {
	cmd := gitCommand(ctx, view.repositories.git, view.directory, args...)
	cmd.Env = append(cmd.Env, environment...)
	cmd.Stdin = input
	output := cappedBuffer{limit: 4 << 20}
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return nil, err
	}

	return output.buffer.Bytes(), nil
}

// prepareReviewCommit writes the merged project as a commit whose parents are the given commits, in order.
// target.BaseOID and target.HeadOID are the two sides that were merged.
func (s *Server) prepareReviewCommit(ctx context.Context, view gitView, target review, prepared reviewMergeInputs, email, message string, parents ...string) (string, error) {
	var merged struct {
		Project json.RawMessage `json:"project"`
	}
	if err := json.Unmarshal(prepared.result.Document, &merged); err != nil || len(merged.Project) == 0 {
		return "", errors.New("merge did not produce a project")
	}
	document := append(merged.Project, '\n')
	manifestResult, err := s.projectTool.VersionManifest(ctx, document)
	if err != nil {
		return "", err
	}
	var manifest versionManifest
	if !manifestResult.OK || json.Unmarshal(manifestResult.Document, &manifest) != nil {
		return "", receiveRejection("invalid_project_version")
	}

	files := make(map[string]string)
	blobs := map[string][]byte{"project.json": document}
	for path, value := range manifest.Metadata {
		blobs[path] = []byte(value)
	}
	for path, value := range blobs {
		oid, err := view.write(ctx, nil, bytes.NewReader(value), "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		files[path] = strings.TrimSpace(string(oid))
	}

	for _, source := range []string{target.BaseOID, target.HeadOID, prepared.ancestorOID} {
		tree, err := readVersionTree(ctx, view, source)
		if err != nil {
			return "", err
		}
		for path := range manifest.Media {
			if _, found := files[path]; !found && tree[path].OID != "" {
				files[path] = tree[path].OID
			}
		}
	}
	if len(files) != len(manifest.Media)+len(blobs) {
		return "", receiveRejection("required_lfs_pointer_missing")
	}

	stage, err := os.MkdirTemp("", "ayotbi-review-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	environment := []string{"GIT_INDEX_FILE=" + filepath.Join(stage, "index")}
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var index strings.Builder
	for _, path := range paths {
		oid := files[path]
		if !gitOID.MatchString(oid) || strings.ContainsAny(path, "\x00\t\n") {
			return "", receiveRejection("invalid_merge_tree")
		}
		index.WriteString("100644 blob " + oid + "\t" + path + "\x00")
	}
	if _, err := view.write(ctx, environment, strings.NewReader(index.String()), "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}

	rawTree, err := view.write(ctx, environment, nil, "write-tree")
	if err != nil {
		return "", err
	}
	tree := strings.TrimSpace(string(rawTree))
	if !gitOID.MatchString(tree) {
		return "", receiveRejection("invalid_merge_tree")
	}

	if _, err := verifiedEmail(email); err != nil {
		return "", err
	}
	environment = []string{"GIT_AUTHOR_NAME=Ayotbi", "GIT_COMMITTER_NAME=Ayotbi",
		"GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_EMAIL=" + email}
	args := []string{"commit-tree", tree}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	rawCommit, err := view.write(ctx, environment, strings.NewReader(message+"\n\nAyotbi-Review: "+target.ID+"\n"), append(args, "-F", "-")...)
	if err != nil {
		return "", err
	}

	commit := strings.TrimSpace(string(rawCommit))
	if !gitOID.MatchString(commit) {
		return "", receiveRejection("invalid_merge_commit")
	}
	return commit, nil
}

// updateReviewBranch merges the current shared version into the review's branch on the server, like GitHub's
// "Update branch". Overlapping edits are left to the desktop app, which can resolve them with the musician.
func (s *Server) updateReviewBranch(w http.ResponseWriter, r *http.Request, session Session, project reviewProject) {
	if !project.role.canWrite() {
		problem(w, http.StatusForbidden, "insufficient_role")
		return
	}
	select {
	case s.receive.slots <- struct{}{}:
		defer func() { <-s.receive.slots }()
	default:
		problem(w, http.StatusServiceUnavailable, "receive_busy")
		return
	}

	ctx := r.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		internal(w, "begin_review_update", err)
		return
	}
	defer tx.Rollback(ctx)
	if err := lockProject(ctx, tx, project.id); err != nil {
		requireRole(w, "", err, false)
		return
	}
	var role Role
	err = tx.QueryRow(ctx, `SELECT m.role FROM memberships m JOIN sessions s ON s.account_id = m.account_id
 WHERE m.project_id = $1 AND m.account_id = $2 AND s.token_hash = $3 AND s.expires_at > now() FOR SHARE OF s`,
		project.id, session.AccountID, session.tokenHash).Scan(&role)
	if !requireRole(w, role, err, role.canWrite()) {
		return
	}
	project.role = role
	if s.git.durable && !requireActiveProject(w, ctx, tx, project.id) {
		return
	}

	view, cleanup, err := s.openReviewView(ctx, tx, project.id)
	if err != nil {
		internal(w, "review_repository", err)
		return
	}
	defer cleanup()
	target, err := readReview(ctx, tx, project.id, r.PathValue("review"))
	if err != nil {
		reviewError(w, "update_review", err)
		return
	}
	refs, err := listReviewRefs(ctx, view)
	if err == nil {
		err = s.hydrateReview(ctx, view, refs, &target)
	}
	if err != nil {
		reviewError(w, "update_review_state", err)
		return
	}
	if target.State != "open" {
		problem(w, http.StatusConflict, "review_not_current")
		return
	}
	main := refs[sharedBranch]
	if main == "" {
		problem(w, http.StatusConflict, "initialize_shared_branch_first")
		return
	}
	included, err := view.isAncestor(ctx, main, target.HeadOID)
	if err != nil {
		internal(w, "update_review_ancestry", err)
		return
	}
	if included {
		if err := s.describeMerge(ctx, tx, view, refs, project, &target); err != nil {
			reviewError(w, "update_review_rules", err)
			return
		}
		writeJSON(w, http.StatusOK, target)
		return
	}

	merging := target
	merging.BaseOID = main
	prepared, err := s.mergeInputs(ctx, view, merging, nil)
	if err != nil {
		reviewError(w, "prepare_review_update", err)
		return
	}
	if !prepared.result.OK {
		if _, err := tx.Exec(ctx, `UPDATE reviews SET validation = 'conflict' WHERE id = $1 AND merged_oid IS NULL`, target.ID); err == nil {
			_ = tx.Commit(ctx)
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": "conflict", "merge": prepared.result})
		return
	}

	var song string
	if err := tx.QueryRow(ctx, `SELECT coalesce(song_id,'') FROM projects WHERE id = $1`, project.id).Scan(&song); err != nil {
		internal(w, "review_song_id", err)
		return
	}
	commit, err := s.prepareReviewCommit(ctx, view, merging, prepared, session.Email, "공용 버전 반영", target.HeadOID, main)
	if err != nil {
		reviewError(w, "prepare_review_update_commit", err)
		return
	}
	validated, err := s.validateVersionTree(ctx, view, project.id, commit, make(map[lfsObject]bool))
	if err != nil {
		reviewError(w, "verify_review_update", err)
		return
	}
	if song != "" && validated.ProjectID != song {
		problem(w, http.StatusConflict, "project_identity_mismatch")
		return
	}

	protection, err := readProtection(ctx, tx, project.id)
	if err != nil {
		internal(w, "read_update_protection", err)
		return
	}
	// The merge commit contains the shared version, so the shared version is the new diff base.
	if err := moveReviewHead(ctx, tx, view, target.ID, target.HeadOID, main, commit, protection); err != nil {
		reviewError(w, "record_review_update", err)
		return
	}
	transaction := "start\nverify " + sharedBranch + " " + main + "\nupdate " + target.SourceRef + " " + commit + " " + target.HeadOID + "\nprepare\ncommit\n"
	if _, err := view.write(ctx, nil, strings.NewReader(transaction), "update-ref", "--stdin"); err != nil {
		problem(w, http.StatusConflict, "review_ref_changed")
		return
	}
	if _, err := tx.Exec(ctx, `UPDATE reviews SET validation = 'clean' WHERE id = $1`, target.ID); err != nil {
		internal(w, "record_review_update_validation", err)
		return
	}
	if err := appendWebActivity(ctx, tx, project.id, session.AccountID, "review.updated", target.ID, map[string]any{
		"title": target.Title, "branch": target.Branch, "author_id": target.AuthorID, "head_oid": commit,
	}); err != nil {
		internal(w, "record_review_update_activity", err)
		return
	}
	if s.git.durable {
		if err := writeNativeBundle(ctx, tx, view.repositories, view.directory, project.id); err != nil {
			writeWebError(w, "persist_review_update", err)
			return
		}
	}

	updated, err := readReview(ctx, tx, project.id, target.ID)
	if err != nil {
		internal(w, "read_updated_review", err)
		return
	}
	refs[target.SourceRef] = commit
	updated.State = "open"
	if err := s.describeMerge(ctx, tx, view, refs, project, &updated); err != nil {
		reviewError(w, "update_review_rules", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		internal(w, "commit_review_update", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}
