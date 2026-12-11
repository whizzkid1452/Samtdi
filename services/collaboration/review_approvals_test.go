package collaboration

import "testing"

func TestSummarizeApprovals(t *testing.T) {
	roles := map[string]Role{"author": Editor, "owner": Owner, "editor": Editor, "reader": Reviewer}

	t.Run("author and read-only reviewers are not counted", func(t *testing.T) {
		summary := summarizeApprovals("author", roles, []approvalEntry{
			{AccountID: "author", State: "approved"},
			{AccountID: "reader", State: "approved"},
			{AccountID: "reader", State: "changes_requested"},
		})
		if summary.Approvals != 0 || summary.ChangesRequested || summary.States["reader"] != "changes_requested" {
			t.Fatalf("uncounted reviews changed the decision: %+v", summary)
		}
	})

	t.Run("latest decisive review wins and comments do not override", func(t *testing.T) {
		summary := summarizeApprovals("author", roles, []approvalEntry{
			{AccountID: "owner", State: "changes_requested"},
			{AccountID: "owner", State: "approved"},
			{AccountID: "owner", State: "commented"},
			{AccountID: "editor", State: "commented"},
		})
		if summary.Approvals != 1 || summary.ChangesRequested || summary.States["owner"] != "approved" || summary.States["editor"] != "commented" {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		if reviewDecision(summary, 1) != "approved" || reviewDecision(summary, 2) != "pending" {
			t.Fatal("decision does not follow the required approvals")
		}
	})

	t.Run("dismissed approvals stop counting", func(t *testing.T) {
		summary := summarizeApprovals("author", roles, []approvalEntry{
			{AccountID: "owner", State: "changes_requested"},
			{AccountID: "owner", State: "approved", Dismissed: true},
			{AccountID: "editor", State: "approved"},
		})
		if summary.Approvals != 1 || summary.ChangesRequested || summary.States["owner"] != "dismissed" {
			t.Fatalf("a dismissed approval must leave the reviewer pending, not revive older changes: %+v", summary)
		}
	})

	t.Run("changes requested blocks the decision", func(t *testing.T) {
		summary := summarizeApprovals("author", roles, []approvalEntry{
			{AccountID: "owner", State: "approved"},
			{AccountID: "editor", State: "changes_requested"},
		})
		if summary.Approvals != 1 || !summary.ChangesRequested || reviewDecision(summary, 1) != "changes_requested" {
			t.Fatalf("unexpected summary: %+v", summary)
		}
	})

	t.Run("members who left are not counted", func(t *testing.T) {
		summary := summarizeApprovals("author", roles, []approvalEntry{{AccountID: "former", State: "approved"}})
		if summary.Approvals != 0 {
			t.Fatal("approval from a former member counted")
		}
	})
}

func TestEvaluateMerge(t *testing.T) {
	codes := func(status mergeStatus) map[string]bool {
		result := map[string]bool{}
		for _, blocker := range status.Blockers {
			result[blocker.Code] = true
			if blocker.Message == "" {
				t.Fatalf("blocker %s has no message", blocker.Code)
			}
		}
		return result
	}
	strict := projectProtection{RequireReview: true, RequiredApprovals: 2, RequireResolved: true, RequireUpToDate: true}

	open := evaluateMerge(mergeInput{Role: Editor, State: "open", Protection: defaultProtection()})
	if !open.CanMerge || open.CanBypass || len(open.Blockers) != 0 {
		t.Fatalf("an unprotected review must be mergeable: %+v", open)
	}

	blocked := evaluateMerge(mergeInput{Role: Editor, State: "open", Protection: strict, Approvals: 1, Changes: true, Unresolved: 2, Behind: true})
	got := codes(blocked)
	if blocked.CanMerge || blocked.CanBypass || !got["approvals_required"] || !got["changes_requested"] || !got["unresolved_comments"] || !got["behind"] {
		t.Fatalf("editor merge conditions: %+v", blocked)
	}
	if blocked.Blockers[0].Message != "승인이 1명 더 필요해요." {
		t.Fatalf("unexpected approval message: %q", blocked.Blockers[0].Message)
	}

	owner := evaluateMerge(mergeInput{Role: Owner, State: "open", Protection: strict, Behind: true})
	if owner.CanMerge || !owner.CanBypass {
		t.Fatalf("owner should be able to merge without waiting: %+v", owner)
	}
	strict.EnforceAdmins = true
	if enforced := evaluateMerge(mergeInput{Role: Owner, State: "open", Protection: strict}); enforced.CanBypass {
		t.Fatal("enforce admins must bind the owner")
	}

	draft := evaluateMerge(mergeInput{Role: Owner, State: "open", Draft: true, Protection: defaultProtection()})
	if draft.CanMerge || draft.CanBypass || !codes(draft)["draft"] {
		t.Fatalf("drafts cannot be merged: %+v", draft)
	}
	reader := evaluateMerge(mergeInput{Role: Reviewer, State: "open", Protection: defaultProtection()})
	if reader.CanMerge || !codes(reader)["insufficient_role"] {
		t.Fatalf("reviewers cannot merge: %+v", reader)
	}
	conflict := evaluateMerge(mergeInput{Role: Owner, State: "open", Conflict: true, Protection: defaultProtection()})
	if conflict.CanMerge || conflict.CanBypass || !codes(conflict)["conflict"] {
		t.Fatalf("conflicts must be solved first: %+v", conflict)
	}
	stale := evaluateMerge(mergeInput{Role: Owner, State: "stale", Protection: defaultProtection()})
	if stale.CanMerge || !codes(stale)["not_current"] {
		t.Fatalf("stale reviews cannot merge: %+v", stale)
	}
	resolvedOnly := evaluateMerge(mergeInput{Role: Editor, State: "open", Protection: projectProtection{RequireResolved: true}, Unresolved: 1})
	if resolvedOnly.CanMerge || !codes(resolvedOnly)["unresolved_comments"] {
		t.Fatalf("resolved comments rule applies without review rule: %+v", resolvedOnly)
	}
}
