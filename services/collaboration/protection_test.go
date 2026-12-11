package collaboration

import (
	"testing"
)

func TestMainUpdateRejection(t *testing.T) {
	open := defaultProtection()
	guarded := defaultProtection()
	guarded.RequireReview = true
	strict := guarded
	strict.EnforceAdmins = true

	cases := []struct {
		name       string
		role       Role
		protection projectProtection
		want       string
	}{
		{"editor without review rule", Editor, open, ""},
		{"owner without review rule", Owner, open, ""},
		{"reviewer is read only", Reviewer, open, "shared_branch_protected"},
		{"editor needs a review", Editor, guarded, "protected_branch"},
		{"owner bypasses by default", Owner, guarded, ""},
		{"owner bound by enforce admins", Owner, strict, "protected_branch"},
		{"editor bound by enforce admins", Editor, strict, "protected_branch"},
	}
	for _, test := range cases {
		if got := mainUpdateRejection(test.role, test.protection); got != test.want {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
}

func TestSharedBranchRejection(t *testing.T) {
	strict := defaultProtection()
	strict.RequireReview, strict.EnforceAdmins = true, true
	advance := gitRefUpdate{old: "1111111111111111111111111111111111111111", new: "2222222222222222222222222222222222222222", ref: sharedBranch}
	create := gitRefUpdate{old: zeroCommit, new: advance.new, ref: sharedBranch}
	remove := gitRefUpdate{old: advance.old, new: zeroCommit, ref: sharedBranch}

	cases := []struct {
		name   string
		scope  receiveScope
		update gitRefUpdate
		want   string
	}{
		{"deletion is always rejected", receiveScope{role: Owner, allowMainUpdates: true, protection: defaultProtection()}, remove, "shared_branch_protected"},
		{"stores without durable writes keep main fixed", receiveScope{role: Owner, protection: defaultProtection()}, advance, "shared_branch_protected"},
		{"editor advances an open project", receiveScope{role: Editor, allowMainUpdates: true, protection: defaultProtection()}, advance, ""},
		{"owner creates main under strict rules", receiveScope{role: Owner, allowMainUpdates: true, protection: strict}, create, ""},
		{"editor cannot create main under review rules", receiveScope{role: Editor, allowMainUpdates: true, protection: strict}, create, "protected_branch"},
		{"owner cannot advance under strict rules", receiveScope{role: Owner, allowMainUpdates: true, protection: strict}, advance, "protected_branch"},
	}
	for _, test := range cases {
		if got := sharedBranchRejection(test.scope, test.update); got != test.want {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
}

func TestProtectionMigrationDefaults(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	var existing string
	if err := pool.QueryRow(ctx, `INSERT INTO projects (title) VALUES ('기존 곡') RETURNING id::text`).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	// Replay the migration against a project that existed before it.
	script, err := migrations.ReadFile("migrations/023_project_protection.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DROP TABLE project_protection`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	var fresh string
	if err := pool.QueryRow(ctx, `INSERT INTO projects (title) VALUES ('새 곡') RETURNING id::text`).Scan(&fresh); err != nil {
		t.Fatal(err)
	}

	old, err := readProtection(ctx, pool, existing)
	if err != nil {
		t.Fatal(err)
	}
	if !old.RequireReview || old.RequiredApprovals != 1 || !old.DismissStale || old.RequireResolved || old.RequireUpToDate || old.EnforceAdmins {
		t.Fatalf("existing project lost its safe defaults: %+v", old)
	}
	created, err := readProtection(ctx, pool, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if created.rules() != defaultProtection() || created.RequireReview {
		t.Fatalf("new project did not use the open defaults: %+v", created)
	}
}

func TestProtectionAPI(t *testing.T) {
	team := newWebTeam(t)

	var current projectProtection
	team.call("reviewer", "GET", "./protection", nil, 200, &current)
	if current.rules() != defaultProtection() {
		t.Fatalf("unexpected defaults: %+v", current)
	}

	strict := map[string]any{"require_review": true, "required_approvals": 2, "dismiss_stale": false,
		"require_resolved": true, "require_up_to_date": true, "enforce_admins": true}
	team.call("editor", "PUT", "./protection", strict, 403, nil)
	team.call("reviewer", "PUT", "./protection", strict, 403, nil)
	team.call("owner", "PUT", "./protection", map[string]any{"require_review": true}, 400, nil)
	invalid := map[string]any{}
	for key, value := range strict {
		invalid[key] = value
	}
	invalid["required_approvals"] = 6
	team.call("owner", "PUT", "./protection", invalid, 400, nil)

	var saved projectProtection
	team.call("owner", "PUT", "./protection", strict, 200, &saved)
	if !saved.RequireReview || saved.RequiredApprovals != 2 || saved.DismissStale || !saved.RequireResolved ||
		!saved.RequireUpToDate || !saved.EnforceAdmins || saved.UpdatedBy != team.ids["owner"] {
		t.Fatalf("protection not saved: %+v", saved)
	}
	team.call("editor", "GET", "./protection", nil, 200, &current)
	if current.rules() != saved.rules() {
		t.Fatalf("members read different rules: %+v", current)
	}

	// Saving identical rules records no extra activity.
	team.call("owner", "PUT", "./protection", strict, 200, nil)
	var events []webActivity
	team.call("reviewer", "GET", "./activity?type=protection", nil, 200, &events)
	if len(events) != 1 || events[0].Action != "protection.changed" || events[0].ActorID != team.ids["owner"] {
		t.Fatalf("protection change was not recorded once: %+v", events)
	}
	team.call("owner", "GET", "/v1/projects/00000000-0000-0000-0000-000000000000/protection", nil, 404, nil)
}
