package prfacts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"testing"
	"time"
)

func TestReadTaskPROwnFailureOnReadyPR(t *testing.T) {
	responses := map[string]string{
		"/repos/example/app/pulls/1":                                           `{"state":"open","user":{"login":"Author"},"head":{"sha":"abc","ref":"feature"}}`,
		"/repos/example/app/pulls/1/reviews?per_page=100":                      "[]",
		"/repos/example/app/commits/abc/status":                                `{"state":"failure","total_count":1,"statuses":[{"state":"failure","context":"build"}]}`,
		"/repos/example/app/commits/abc/check-runs?per_page=100&filter=latest": `{"total_count":0,"check_runs":[]}`,
		"/user": `{"login":"author"}`,
	}
	get := func(_ context.Context, path string, dst any) error {
		if _, ok := responses[path]; !ok {
			return fmt.Errorf("unexpected path %s", path)
		}
		return json.Unmarshal([]byte(responses[path]), dst)
	}
	for _, own := range []bool{true, false} {
		if !own {
			responses["/user"] = `{"login":"other"}`
		}
		st, _, branch, err := prfacts.ReadTaskPR(t.Context(), get, "example/app", 1, true)
		if err != nil || branch != "feature" || st.Own() != own || st.Checks() != "failure" {
			t.Fatalf("branch=%s own=%v checks=%s error=%v", branch, st.Own(), st.Checks(), err)
		}
	}
}

func TestInboxCISharedEpisode(t *testing.T) {
	now := time.Now().UTC()
	r := prfacts.FailureReceipt{First: now, Latest: now, Owner: "one", HandedOff: true}
	if got := r.Observe(now.Add(time.Second), now.Add(-time.Second)); got.Owner != "one" || !got.HandedOff {
		t.Fatal("second poll stole the receipt")
	}
	if got := r.Observe(now.Add(2*time.Second), now.Add(time.Second)); got.Owner != "" || got.HandedOff {
		t.Fatal("new failure lost")
	}
}
