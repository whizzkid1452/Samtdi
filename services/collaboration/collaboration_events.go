package collaboration

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// appendNotifiedActivity records a project event and notifies the given members, never the actor.
func appendNotifiedActivity(ctx context.Context, tx pgx.Tx, project, actor, action, subject string, detail map[string]any, recipients []string) error {
	if detail == nil {
		detail = map[string]any{}
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO web_activity(project_id, actor_id, action, subject_id, detail)
 VALUES ($1, NULLIF($2,'')::uuid, $3, $4, $5) RETURNING id`, project, actor, action, subject, detail).Scan(&id); err != nil {
		return err
	}
	if len(recipients) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO web_notifications (recipient_id, activity_id)
 SELECT m.account_id, $3 FROM memberships m WHERE m.project_id = $1 AND m.account_id = ANY($2::uuid[])
 AND m.account_id IS DISTINCT FROM NULLIF($4,'')::uuid ON CONFLICT DO NOTHING`, project, recipients, id, actor)
	return err
}

func requestedReviewers(ctx context.Context, tx pgx.Tx, reviewID string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT account_id::text FROM review_reviewers WHERE review_id = $1`, reviewID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// recordPushedBranches adds a "올렸어요" event for every branch a push created or moved.
func recordPushedBranches(ctx context.Context, tx pgx.Tx, view gitView, projectID, actorID string, before, after map[string]string, advanced map[string]string) error {
	for ref, head := range after {
		if before[ref] == head || !strings.HasPrefix(ref, "refs/heads/") {
			continue
		}
		detail := map[string]any{"branch": strings.TrimPrefix(ref, "refs/heads/"), "head_oid": head, "previous_oid": before[ref],
			"created": before[ref] == ""}
		if before[ref] != "" {
			if raw, err := view.read(ctx, 64, "rev-list", "--count", "--max-count=1000", before[ref]+".."+head); err == nil {
				if count, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
					detail["commits"] = count
				}
			}
		}
		subject := projectID
		if review := advanced[ref]; review != "" {
			detail["review_id"] = review
			subject = review
		}
		if err := appendWebActivity(ctx, tx, projectID, actorID, "branch.pushed", subject, detail); err != nil {
			return err
		}
	}
	return nil
}
