package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type nativeVersionSummary struct {
	Summary     *string `json:"summary"`
	CanGenerate bool    `json:"can_generate"`
}

type versionSummaryKey struct {
	project string
	commit  string
}

func resolveSummaryVersion(ctx context.Context, view gitView, r *http.Request) (versionSummaryKey, error) {
	query := r.URL.Query()
	commit := query.Get("commit")
	if !gitOID.MatchString(commit) {
		return versionSummaryKey{}, webProblem{http.StatusBadRequest, "invalid_git_commit"}
	}

	branches, err := listNativeBranches(ctx, view)
	if err != nil {
		return versionSummaryKey{}, err
	}
	branch, ok := nativeBranchHead(branches, query.Get("branch"))
	if !ok {
		return versionSummaryKey{}, pgx.ErrNoRows
	}
	if _, err := selectNativeVersion(ctx, view, branch, commit); err != nil {
		return versionSummaryKey{}, err
	}
	return versionSummaryKey{project: r.PathValue("project"), commit: commit}, nil
}

func (s *Server) canGenerateVersionSummary(ctx context.Context, project, account string) (bool, error) {
	var canGenerate bool
	err := s.pool.QueryRow(ctx, `
SELECT m.role IN ('owner', 'editor') AND p.archived_at IS NULL
FROM memberships m JOIN projects p ON p.id=m.project_id
WHERE m.project_id=$1 AND m.account_id=$2`, project, account).Scan(&canGenerate)
	return canGenerate, err
}

func readVersionSummary(ctx context.Context, db rowQuerier, key versionSummaryKey) (*string, error) {
	var summary *string
	err := db.QueryRow(ctx, `SELECT summary FROM native_version_summaries WHERE project_id=$1 AND commit_oid=$2`,
		key.project, key.commit).Scan(&summary)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return summary, err
}

func (s *Server) readNativeVersionSummary(w http.ResponseWriter, r *http.Request, session Session) {
	s.withNativeView(w, r, session, func(ctx context.Context, view gitView) error {
		key, err := resolveSummaryVersion(ctx, view, r)
		if err != nil {
			return err
		}
		canGenerate, err := s.canGenerateVersionSummary(ctx, key.project, session.AccountID)
		if err != nil {
			return err
		}
		summary, err := readVersionSummary(ctx, s.pool, key)
		if err != nil {
			return err
		}

		writeJSON(w, http.StatusOK, nativeVersionSummary{Summary: summary, CanGenerate: canGenerate})
		return nil
	})
}

func (s *Server) generateNativeVersionSummary(w http.ResponseWriter, r *http.Request, session Session) {
	var key versionSummaryKey
	var changes commitChanges
	var summary *string
	prepared, cached := false, false
	s.withNativeView(w, r, session, func(ctx context.Context, view gitView) error {
		var err error
		key, err = resolveSummaryVersion(ctx, view, r)
		if err != nil {
			return err
		}
		canGenerate, err := s.canGenerateVersionSummary(ctx, key.project, session.AccountID)
		if err != nil {
			return err
		}
		if !canGenerate {
			return webProblem{http.StatusForbidden, "version_summary_write_forbidden"}
		}

		summary, err = readVersionSummary(ctx, s.pool, key)
		if err != nil {
			return err
		}
		cached = summary != nil
		if !cached {
			changes, summary, err = s.compareNativeVersion(ctx, view, key.commit)
			if err != nil {
				return err
			}
		}
		prepared = true
		return nil
	})
	if !prepared {
		return
	}

	// The repository and its Git slot have been released before a model request can start.
	if changes.TotalChanges > 0 {
		var err error
		summary, err = s.generateSharedSummary(w, r, key, session.AccountID, changes)
		if err != nil {
			writeWebError(w, "generate_version_summary", err)
			return
		}
	} else if !cached {
		if _, err := s.pool.Exec(r.Context(), `
INSERT INTO native_version_summaries (project_id, commit_oid, summary)
VALUES ($1,$2,$3) ON CONFLICT (project_id, commit_oid) DO NOTHING`, key.project, key.commit, *summary); err != nil {
			writeWebError(w, "save_version_summary", err)
			return
		}
	}

	writeJSON(w, http.StatusOK, nativeVersionSummary{Summary: summary, CanGenerate: true})
}

func (s *Server) compareNativeVersion(ctx context.Context, view gitView, commit string) (commitChanges, *string, error) {
	var changes commitChanges
	data, err := view.read(ctx, 4096, "rev-list", "--parents", "-n", "1", commit)
	if err != nil {
		return changes, nil, err
	}
	parents := strings.Fields(string(data))
	if len(parents) == 0 || parents[0] != commit {
		return changes, nil, errors.New("invalid commit ancestry")
	}
	if len(parents) == 1 {
		message := "프로젝트 최초 버전"
		return changes, &message, nil
	}
	if !gitOID.MatchString(parents[1]) {
		return changes, nil, errors.New("invalid first parent")
	}

	before, after, err := reviewDocuments(ctx, view, parents[1], commit)
	if err != nil {
		return changes, nil, err
	}
	diff, err := s.projectTool.MusicDiff(ctx, before, after)
	if err != nil || !diff.OK {
		return changes, nil, webProblem{http.StatusConflict, "version_summary_diff_unavailable"}
	}

	changes, err = groupVersionChanges(diff.Document)
	if err != nil {
		return changes, nil, err
	}
	if changes.TotalChanges == 0 {
		message := "음악 편집 변경 없음"
		return changes, &message, nil
	}
	return changes, nil, nil
}

func groupVersionChanges(document json.RawMessage) (commitChanges, error) {
	var diff struct {
		Changes []struct {
			Object struct{ Kind string }
			Kind   string
		}
	}
	if err := json.Unmarshal(document, &diff); err != nil || diff.Changes == nil {
		return commitChanges{}, errors.New("invalid music diff")
	}

	type groupKey struct{ object, action string }
	counts := make(map[groupKey]int)
	for _, change := range diff.Changes {
		if !commitChangeField.MatchString(change.Object.Kind) || commitActionLabels[change.Kind] == "" {
			return commitChanges{}, errors.New("invalid music change")
		}
		counts[groupKey{change.Object.Kind, change.Kind}]++
	}

	groups := make([]commitChangeGroup, 0, len(counts))
	for key, count := range counts {
		groups = append(groups, commitChangeGroup{Kind: key.object, Action: key.action, Count: count})
	}
	slices.SortFunc(groups, func(a, b commitChangeGroup) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		if order := strings.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return strings.Compare(a.Action, b.Action)
	})
	return commitChanges{TotalChanges: len(diff.Changes), Groups: groups[:min(len(groups), maxCommitChangeGroups)]}, nil
}

func (s *Server) generateSharedSummary(w http.ResponseWriter, r *http.Request, key versionSummaryKey, account string, changes commitChanges) (*string, error) {
	if s.qwen == nil {
		return nil, webProblem{http.StatusServiceUnavailable, "assistant_unavailable"}
	}

	ctx := r.Context()
	claim := randomToken()
	summary, err := s.claimVersionSummary(ctx, key, account, claim)
	if err != nil || summary != nil {
		return summary, err
	}

	draft, draftErr := s.completeChangeMessage(w, r, changes)
	// Finish or release the claim even when the browser leaves the version screen.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if draftErr != nil {
		if _, err := s.pool.Exec(finish, `
DELETE FROM native_version_summaries WHERE project_id=$1 AND commit_oid=$2 AND claim=$3`,
			key.project, key.commit, claim); err != nil {
			reportOperation("release_version_summary_claim", err)
		}
		return nil, draftErr
	}

	result, err := s.pool.Exec(finish, `
UPDATE native_version_summaries SET summary=$4, claim=NULL, claim_until=NULL
WHERE project_id=$1 AND commit_oid=$2 AND claim=$3`, key.project, key.commit, claim, draft.Message)
	if err != nil {
		return nil, err
	}
	if result.RowsAffected() != 1 {
		return nil, webProblem{http.StatusConflict, "version_summary_pending"}
	}
	return &draft.Message, nil
}

func (s *Server) claimVersionSummary(ctx context.Context, key versionSummaryKey, account, claim string) (*string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// A crashed worker's claim lasts longer than the provider and persistence deadlines.
	result, err := tx.Exec(ctx, `
INSERT INTO native_version_summaries (project_id, commit_oid, claim, claim_until)
VALUES ($1,$2,$3, now() + make_interval(secs => $4))
ON CONFLICT (project_id, commit_oid) DO UPDATE SET claim=EXCLUDED.claim, claim_until=EXCLUDED.claim_until
WHERE native_version_summaries.summary IS NULL AND native_version_summaries.claim_until <= now()`,
		key.project, key.commit, claim, (3 * qwenRequestTimeout).Seconds())
	if err != nil {
		return nil, err
	}
	if result.RowsAffected() == 0 {
		summary, err := readVersionSummary(ctx, tx, key)
		if err != nil || summary != nil {
			return summary, err
		}
		return nil, webProblem{http.StatusConflict, "version_summary_pending"}
	}

	reserved, err := s.reserveAssistantBudget(ctx, tx, account)
	if err != nil {
		return nil, err
	}
	if !reserved {
		return nil, webProblem{http.StatusTooManyRequests, "assistant_daily_limit"}
	}
	// Refresh the lease after acquiring the shared quota rows, immediately before commit.
	if _, err := tx.Exec(ctx, `UPDATE native_version_summaries
SET claim_until=clock_timestamp() + make_interval(secs => $3) WHERE project_id=$1 AND commit_oid=$2`,
		key.project, key.commit, (3 * qwenRequestTimeout).Seconds()); err != nil {
		return nil, err
	}
	return nil, tx.Commit(ctx)
}
