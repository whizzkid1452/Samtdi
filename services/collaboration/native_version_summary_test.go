package collaboration

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sync"
	"testing"
)

func TestGroupVersionChanges(t *testing.T) {
	document := json.RawMessage(`{"changes":[
		{"object":{"kind":"track","id":"secret track id"},"kind":"modified","property":"/name","after":"private name"},
		{"object":{"kind":"audioClip"},"kind":"added"},
		{"object":{"kind":"track"},"kind":"modified","property":"/gainDb"}
	]}`)
	grouped, err := groupVersionChanges(document)
	want := commitChanges{TotalChanges: 3, Groups: []commitChangeGroup{
		{Kind: "track", Action: "modified", Count: 2}, {Kind: "audioClip", Action: "added", Count: 1},
	}}
	if err != nil || !reflect.DeepEqual(grouped, want) {
		t.Fatalf("unexpected change groups: %+v, %v", grouped, err)
	}
}

func TestVersionSummaryClaimAndSharedQuota(t *testing.T) {
	pool := integrationPool(t)
	first, _ := seedNative(t, pool, "summary-first")
	second, _ := seedNative(t, pool, "summary-second")
	project := seedProject(t, pool, map[string]Role{first: Owner, second: Editor})
	key := versionSummaryKey{project: project, commit: "commit"}
	server := &Server{pool: pool, config: Config{Assistant: AssistantConfig{DailyLimit: 2, AccountDailyLimit: 1}}}
	ctx := t.Context()

	type attempt struct {
		account string
		err     error
	}
	start := make(chan struct{})
	finished := make(chan attempt, 2)
	var group sync.WaitGroup
	for _, account := range []string{first, second} {
		group.Go(func() {
			<-start
			_, err := server.claimVersionSummary(ctx, key, account, account)
			finished <- attempt{account, err}
		})
	}
	close(start)
	group.Wait()
	close(finished)

	var winner, pending string
	for outcome := range finished {
		var failure webProblem
		switch {
		case outcome.err == nil:
			winner = outcome.account
		case errors.As(outcome.err, &failure) && failure.status == http.StatusConflict:
			pending = outcome.account
		default:
			t.Fatalf("unexpected claim result: %v", outcome.err)
		}
	}
	if winner == "" || pending == "" {
		t.Fatal("expected one winner and one pending request")
	}

	if reserved, err := server.reserveAssistantRequest(ctx, winner); err != nil || reserved {
		t.Fatalf("native and web should share the account limit: %v %v", reserved, err)
	}

	// Simulate a worker dying before it could persist a provider response.
	if _, err := pool.Exec(ctx, "UPDATE native_version_summaries SET claim_until=now() WHERE project_id=$1", project); err != nil {
		t.Fatal(err)
	}
	if _, err := server.claimVersionSummary(ctx, key, pending, pending); err != nil {
		t.Fatalf("expired claim was not reclaimed: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE native_version_summaries SET summary='변경 요약', claim=NULL, claim_until=NULL
WHERE project_id=$1 AND claim=$2`, project, pending); err != nil {
		t.Fatal(err)
	}
	saved, err := server.claimVersionSummary(ctx, key, winner, "retry")
	if err != nil || saved == nil || *saved != "변경 요약" {
		t.Fatalf("saved summary should bypass the exhausted budget: %v, %v", saved, err)
	}
}
