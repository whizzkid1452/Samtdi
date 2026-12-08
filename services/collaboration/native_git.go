package collaboration

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"
)

const nativeBundleLimit = 32 << 20

func (s *Server) nativeGitOrigin() string {
	if s.git.origin != "" {
		return s.git.origin
	}
	return s.origin
}

// An ephemeral repository contains only the last committed bundle and the
// objects received by this request. It is discarded even if the push fails.
func (s *Server) openNativeRepository(ctx context.Context, db rowQuerier, projectID string) (*GitRepositories, string, func(), error) {
	repositories := s.git
	if !repositories.durable {
		repo, err := repositories.repository(ctx, projectID)
		return repositories, repo, func() {}, err
	}

	root, err := os.MkdirTemp(repositories.root, "request-")
	if err != nil {
		return nil, "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(root) }
	temporary := *repositories
	temporary.root = root

	repo, err := temporary.repository(ctx, projectID)
	if err == nil {
		err = loadNativeBundle(ctx, db, &temporary, repo, projectID)
	}
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}
	return &temporary, repo, cleanup, nil
}

func loadNativeBundle(ctx context.Context, db rowQuerier, git *GitRepositories, repo, projectID string) error {
	var bundle []byte
	err := db.QueryRow(ctx, "SELECT bundle FROM native_git_bundles WHERE project_id=$1", projectID).Scan(&bundle)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	path := filepath.Join(git.root, "restore.bundle")
	if err := os.WriteFile(path, bundle, 0600); err != nil {
		return err
	}
	defer os.Remove(path)

	_, err = git.run(ctx, repo, "fetch", "--no-tags", "--no-write-fetch-head", path,
		"+refs/heads/*:refs/heads/*", "+"+reviewRefNamespace+"*:"+reviewRefNamespace+"*")
	return err
}

func saveNativeRepository(ctx context.Context, tx pgx.Tx, git *GitRepositories, repo, projectID, song string) error {
	refs, err := git.run(ctx, repo, "for-each-ref", "--format=%(refname)", sharedBranch)
	if err != nil {
		return err
	}
	if string(refs) != sharedBranch+"\n" {
		// Git rejected the first update after the validation hook.
		return nil
	}

	if err := writeNativeBundle(ctx, tx, git, repo, projectID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE projects SET song_id=$2 WHERE id=$1 AND song_id IS NULL", projectID, song); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func writeNativeBundle(ctx context.Context, tx pgx.Tx, git *GitRepositories, repo, projectID string) error {
	path := filepath.Join(git.root, "save.bundle")
	if _, err := git.run(ctx, repo, "bundle", "create", path, "--branches", "--glob="+reviewRefNamespace+"*"); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() > nativeBundleLimit {
		return webProblem{http.StatusRequestEntityTooLarge, "git_history_too_large"}
	}

	bundle, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO native_git_bundles(project_id,bundle) VALUES ($1,$2)
 ON CONFLICT(project_id) DO UPDATE SET bundle=EXCLUDED.bundle`, projectID, bundle)
	return err
}

// Git's final receive status is sent only after PostgreSQL commits the bundle.
type gitReceiveResponse struct {
	header http.Header
	status int
	body   cappedBuffer
}

func newGitReceiveResponse() *gitReceiveResponse {
	return &gitReceiveResponse{header: make(http.Header), status: http.StatusOK, body: cappedBuffer{limit: 1 << 20}}
}

func (response *gitReceiveResponse) Header() http.Header { return response.header }

func (response *gitReceiveResponse) WriteHeader(status int) { response.status = status }

func (response *gitReceiveResponse) Write(data []byte) (int, error) { return response.body.Write(data) }

func (response *gitReceiveResponse) flush(w http.ResponseWriter) {
	for key, value := range response.header {
		w.Header()[key] = value
	}
	w.WriteHeader(response.status)
	_, _ = w.Write(response.body.buffer.Bytes())
}
