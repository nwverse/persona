package models

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/testkit"
)

// The tests that need Postgres (the key rotation's) run on a database of their own (dbtest, #583); without
// PERSONA_TEST_DATABASE_URL they skip. Run with a throw-away HOME (testhome), as the root package's tests are: nothing
// here may write the default ~/.persona. Each test gets the root package's five minutes, so a test that moved here
// from the root still fails by name when it hangs. Outbound HTTP stays on this machine (testkit.LocalHTTPOnly) so
// provider-list refreshes for fixture vendor domains never reach real model vendors (#52654).
func TestMain(m *testing.M) {
	testkit.LimitEachTest(5 * time.Minute) // a hung test fails by name, not the run at -timeout (#24464)
	testkit.LocalHTTPOnly()
	os.Exit(testhome.Main(func() int { return dbtest.Main(m) }))
}

func TestProviderListRefreshBlocksExternalHostsAndAllowsLocalHTTPTest(t *testing.T) {
	testkit.AssertLocalHTTPOnly(t)

	localCatalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"local-model-1"}]}`))
	}))
	defer localCatalog.Close()

	s, _, _ := modelService(t)
	ctx := context.Background()
	key, err := s.SealKey("test-key")
	if err != nil {
		t.Fatal(err)
	}
	external := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{Name: "ext", Kind: "api", API: "messages", BaseURL: "https://api.example.com", Model: "example-model"},
		KeySealed:       key,
	}
	local := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{Name: "local", Kind: "api", API: "messages", BaseURL: localCatalog.URL, Model: "local-model-1"},
		KeySealed:       key,
	}
	putLaunchers(t, s, external, local)

	_, extState := s.gatewayModelSnapshot(ctx, external, true, true)
	if extState != assistantwire.GatewayModelFailed {
		t.Fatalf("external gateway refresh state = %q, want %q", extState, assistantwire.GatewayModelFailed)
	}
	localSnap, localState := s.gatewayModelSnapshot(ctx, local, true, true)
	if localState != assistantwire.GatewayModelReady || localSnap.GatewayCatalog == nil || len(localSnap.GatewayCatalog.Models) != 1 || localSnap.GatewayCatalog.Models[0].ID != "local-model-1" {
		t.Fatalf("local httptest gateway refresh failed: state=%q catalog=%+v", localState, localSnap.GatewayCatalog)
	}
}
