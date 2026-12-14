package upgrade

import (
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPublishedHubPolicy(t *testing.T) {
	declaration, err := PublishedHubPolicy()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := ParseHubPolicy(declaration)
	if err != nil || policy.rules.Format != 1 || policy.rules.HubFrom != 0 || policy.rules.ManagerFrom != 0 {
		t.Fatalf("expected format 1 without a Hub or Manager cutover: %s, %v", declaration, err)
	}
	for track, want := range map[db.MigrationTrack]db.GenerationRange{
		db.HubMigrationTrack():     {Min: 1, Max: 2},
		db.ManagerMigrationTrack(): {Min: 1, Max: 1},
	} {
		got := db.CurrentCompatibility(track)
		if got.Track != track || got.Read != want || got.Write != want {
			t.Errorf("%s: want read and write %+v, got %+v", track, want, got)
		}
	}
}

func TestHistoricalHubPreflight(t *testing.T) {
	// v0.16.0 shipped an undeclared policy but could read the format-only
	// declaration shipped by v0.17.0. Only the latter requests a preflight.
	for _, tc := range []struct {
		source   string
		declared bool
	}{
		{`{}`, false},
		{`{"format":1}`, true},
		{`{"format":1,"client":{}}`, true},
	} {
		policy, err := ParseHubPolicy([]byte(tc.source))
		if err != nil || policy.Declared() != tc.declared || !policy.Empty() {
			t.Errorf("parse %s: got %+v, %v", tc.source, policy, err)
		}
	}
	for _, source := range []string{
		`{"format":1,"unknown":false}`,
		`{"format":1,"client":{"unknown":0}}`,
		`{"format":1,"config":[{"path":"sample","unknown":true}]}`,
	} {
		if _, err := ParseHubPolicy([]byte(source)); err == nil {
			t.Errorf("accepted unknown preflight field in %s", source)
		}
	}
}

func TestCompiledHubPolicyRequiresRegisteredStep(t *testing.T) {
	if _, err := compiledHubPolicy([]byte(`{"format":1,"hub_from_generation":1}`), HubMigrationRegistry()); err != nil {
		t.Fatalf("explicit Web bundle review retirement: %v", err)
	}
	for _, source := range []string{
		`{"format":1,"hub_from_generation":2}`,
		`{"format":1,"manager_from_generation":1}`,
	} {
		if _, err := compiledHubPolicy([]byte(source), webBundleReviewRegistry()); err == nil {
			t.Errorf("accepted an unregistered predecessor or track in %s", source)
		}
	}
}

func TestCompiledHubPolicySource(t *testing.T) {
	for _, source := range []string{
		``, `{}`, `{"format":2}`, `{"format":1,"client":{}}`, `{"format":1,"client":null}`,
		`{"format":1,"client":{"min_client_protocol":2}}`, `{"format":1,"client":{"min_app_build":50}}`,
		`{"format":1,"hub_from_generation":1}`, `{"format":1,"config":[{"path":""}]}`,
	} {
		if _, err := compiledHubPolicy([]byte(source), Registry{}); err == nil {
			t.Errorf("accepted invalid compiled source %q", source)
		}
	}
	declaration, err := compiledHubPolicy([]byte(`{"format":1,"extensions":true,"config":[{"path":"sample"}]}`), Registry{})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := ParseHubPolicy(declaration)
	if err != nil || !policy.ReadsExtensions() || !policy.ReadsHubConfig() ||
		policy.rules.Client != (clientRule{MinAppBuild: proto.MinAppBuild, MinClientProtocol: proto.MinClientProtocol}) {
		t.Fatalf("compiled policy: %+v, %v", policy, err)
	}
}
