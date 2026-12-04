package collaboration

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type nativeBranch struct {
	Name string `json:"name"`
	Head string `json:"head"`
}

type nativeCommit struct {
	ID      string    `json:"id"`
	Subject string    `json:"subject"`
	Date    time.Time `json:"date"`
}

type nativeFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  bool   `json:"lfs"`
}

type nativeHistory struct {
	Origin   string         `json:"origin"`
	Branches []nativeBranch `json:"branches"`
	Branch   string         `json:"branch,omitempty"`
	Commit   string         `json:"commit,omitempty"`
	Commits  []nativeCommit `json:"commits"`
	Files    []nativeFile   `json:"files"`
}

func (s *Server) nativeVersionRoutes() {
	base := "/v1/projects/{project}/native-versions"
	s.mux.HandleFunc("GET "+base, s.withSession(s.readNativeVersions))
	s.mux.HandleFunc("GET "+base+"/file", s.withSession(s.serveNativeFile))
	s.mux.HandleFunc("GET "+base+"/summary", s.withSession(s.readNativeVersionSummary))
	s.mux.HandleFunc("POST "+base+"/summary", s.withSession(s.generateNativeVersionSummary))
}

func (s *Server) withNativeView(w http.ResponseWriter, r *http.Request, session Session, read func(context.Context, gitView) error) {
	if !s.webRead(w, r, session) {
		return
	}
	select {
	case s.git.slots <- struct{}{}:
		defer func() { <-s.git.slots }()
	default:
		problem(w, http.StatusServiceUnavailable, "git_busy")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), gitTransferLimit)
	defer cancel()
	repositories, repo, cleanup, err := s.openNativeRepository(ctx, s.pool, r.PathValue("project"))
	if err == nil {
		defer cleanup()
		err = read(ctx, gitView{repositories: repositories, directory: repo})
	}
	if err != nil {
		writeWebError(w, "read_native_version", err)
	}
}

func listNativeBranches(ctx context.Context, view gitView) ([]nativeBranch, error) {
	data, err := view.read(ctx, 1<<20, "for-each-ref", "--format=%(objectname)%09%(refname:strip=2)", "refs/heads/")
	if err != nil {
		return nil, err
	}
	branches := make([]nativeBranch, 0)
	for _, row := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if row == "" {
			continue
		}
		head, name, ok := strings.Cut(row, "\t")
		if !ok || name == "" || !gitOID.MatchString(head) {
			return nil, errors.New("invalid branch listing")
		}
		branches = append(branches, nativeBranch{Name: name, Head: head})
	}
	return branches, nil
}

func nativeBranchHead(branches []nativeBranch, name string) (nativeBranch, bool) {
	for _, branch := range branches {
		if branch.Name == name {
			return branch, true
		}
	}
	return nativeBranch{}, false
}

func selectNativeVersion(ctx context.Context, view gitView, branch nativeBranch, commit string) (string, error) {
	if commit == "" || commit == branch.Head {
		return branch.Head, nil
	}
	if !gitOID.MatchString(commit) {
		return "", webProblem{http.StatusBadRequest, "invalid_git_commit"}
	}
	if _, err := view.read(ctx, 16, "merge-base", "--is-ancestor", commit, branch.Head); err != nil {
		return "", pgx.ErrNoRows
	}
	return commit, nil
}

func listNativeCommits(ctx context.Context, view gitView, head string) ([]nativeCommit, error) {
	data, err := view.read(ctx, 1<<20, "log", "--max-count=50", "-z", "--encoding=UTF-8", "--format=%H%x00%ct%x00%<(160,trunc)%s", head)
	if err != nil {
		return nil, err
	}

	commits := make([]nativeCommit, 0)
	fields := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	if len(fields)%3 != 0 {
		return nil, errors.New("invalid commit listing")
	}
	for i := 0; i < len(fields); i += 3 {
		seconds, err := strconv.ParseInt(fields[i+1], 10, 64)
		if err != nil || !gitOID.MatchString(fields[i]) || seconds < -62135596800 || seconds > 253402300799 {
			return nil, errors.New("invalid commit metadata")
		}
		commits = append(commits, nativeCommit{ID: fields[i], Subject: strings.TrimSpace(fields[i+2]), Date: time.Unix(seconds, 0).UTC()})
	}
	return commits, nil
}

func isNativeAsset(path string) bool {
	return strings.HasPrefix(path, "assets/") || strings.HasPrefix(path, "plugin-states/")
}

func nativeAssetPointer(ctx context.Context, view gitView, entry versionTreeEntry) (lfsObject, error) {
	pointer, err := readVersionBlob(ctx, view, entry, 256)
	if err != nil {
		return lfsObject{}, err
	}
	_, suffix, ok := bytes.Cut(pointer, []byte("\noid sha256:"))
	if !ok {
		return lfsObject{}, errors.New("missing asset pointer")
	}
	oid, _, _ := bytes.Cut(suffix, []byte("\n"))
	return parseLFSPointer(pointer, string(oid))
}

func listNativeFiles(ctx context.Context, view gitView, commit string) ([]nativeFile, error) {
	entries, err := readVersionTree(ctx, view, commit)
	if err != nil {
		return nil, err
	}

	files := make([]nativeFile, 0, len(entries))
	for path, entry := range entries {
		file := nativeFile{Path: path, Size: int64(entry.Size), LFS: isNativeAsset(path) && entry.Size > 0}
		if file.LFS {
			object, err := nativeAssetPointer(ctx, view, entry)
			if err != nil {
				return nil, err
			}
			file.Size = object.Size
		}
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

func (s *Server) readNativeVersions(w http.ResponseWriter, r *http.Request, session Session) {
	s.withNativeView(w, r, session, func(ctx context.Context, view gitView) error {
		branches, err := listNativeBranches(ctx, view)
		if err != nil {
			return err
		}

		result := nativeHistory{Origin: s.origin, Branches: branches, Commits: []nativeCommit{}, Files: []nativeFile{}}
		if len(branches) == 0 {
			writeJSON(w, http.StatusOK, result)
			return nil
		}

		requested := r.URL.Query().Get("branch")
		if requested == "" {
			requested = "main"
			if !slices.ContainsFunc(branches, func(branch nativeBranch) bool { return branch.Name == requested }) {
				requested = branches[0].Name
			}
		}
		branch, ok := nativeBranchHead(branches, requested)
		if !ok {
			return pgx.ErrNoRows
		}

		result.Branch = branch.Name
		result.Commit, err = selectNativeVersion(ctx, view, branch, r.URL.Query().Get("commit"))
		if err != nil {
			return err
		}
		result.Commits, err = listNativeCommits(ctx, view, branch.Head)
		if err != nil {
			return err
		}
		result.Files, err = listNativeFiles(ctx, view, result.Commit)
		if err != nil {
			return err
		}

		writeJSON(w, http.StatusOK, result)
		return nil
	})
}

func (s *Server) serveNativeFile(w http.ResponseWriter, r *http.Request, session Session) {
	query := r.URL.Query()
	name := query.Get("path")
	if name == "" || query.Get("commit") == "" || query.Get("branch") == "" {
		problem(w, http.StatusBadRequest, "invalid_git_file_request")
		return
	}

	s.withNativeView(w, r, session, func(ctx context.Context, view gitView) error {
		branches, err := listNativeBranches(ctx, view)
		if err != nil {
			return err
		}
		branch, ok := nativeBranchHead(branches, query.Get("branch"))
		if !ok {
			return pgx.ErrNoRows
		}
		commit, err := selectNativeVersion(ctx, view, branch, query.Get("commit"))
		if err != nil {
			return err
		}
		entries, err := readVersionTree(ctx, view, commit)
		if err != nil {
			return err
		}
		entry, exists := entries[name]
		if !exists {
			return pgx.ErrNoRows
		}

		var body io.Reader
		length := int64(entry.Size)
		if isNativeAsset(name) && entry.Size > 0 {
			object, err := nativeAssetPointer(ctx, view, entry)
			if err != nil {
				return err
			}
			asset, err := s.openNativeAsset(ctx, r.PathValue("project"), object)
			if err != nil {
				return err
			}
			defer asset.Close()
			body, length = asset, object.Size
		} else {
			raw, err := readVersionBlob(ctx, view, entry, projectDocumentLimit)
			if err != nil {
				return err
			}
			body = bytes.NewReader(raw)
		}

		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		if r.Method != http.MethodHead {
			_, _ = io.CopyN(w, body, length)
		}
		return nil
	})
}

func (s *Server) openNativeAsset(ctx context.Context, projectID string, object lfsObject) (io.ReadCloser, error) {
	if s.blobs == nil {
		return nil, webProblem{http.StatusServiceUnavailable, "storage_unavailable"}
	}

	body, meta, err := s.blobs.Open(ctx, lfsKey(projectID, object.OID))
	if err != nil {
		return nil, err
	}
	if meta.Size != object.Size || meta.SHA256 != object.OID {
		body.Close()
		return nil, errors.New("invalid native asset metadata")
	}
	return body, nil
}
