package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type webBundleModelHost struct{ Host }

func (webBundleModelHost) Store() platform.Store              { return nil }
func (webBundleModelHost) Lang(context.Context) i18n.Lang     { return "en" }
func (webBundleModelHost) MainMachine(context.Context) string { return "fixture-computer" }
func (webBundleModelHost) AssistantID() string                { return "fixture-manager" }

func (webBundleModelHost) Settings(context.Context) SettingsView {
	return SettingsView{launcher: "claude"}
}

func (webBundleModelHost) Hello(context.Context) assistantwire.Hello {
	return assistantwire.Hello{WebBundleReviewSelection: true}
}

func TestWebBundleReviewDirectAPISelection(t *testing.T) {
	type payload struct {
		Model     string `json:"model"`
		Reasoning *struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
	}
	for _, tc := range []struct {
		name, configured, effort, want string
	}{
		{name: "low with no connection default", effort: "low", want: "low"},
		{name: "high with no connection default", effort: "high", want: "high"},
		{name: "off with no connection default", effort: "off", want: "none"},
		{name: "switching models clears the old effort", configured: "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var outbound payload
				if err := json.NewDecoder(r.Body).Decode(&outbound); err != nil || r.URL.Path != "/v1/responses" {
					t.Errorf("review request: %s, %v", r.URL.Path, err)
				}
				if outbound.Model != "gpt-alternate" || tc.want == "" && outbound.Reasoning != nil ||
					tc.want != "" && (outbound.Reasoning == nil || outbound.Reasoning.Effort != tc.want) {
					t.Errorf("review sent %+v; want model gpt-alternate and effort %q", outbound, tc.want)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n",
					`{"verdict":"PASS","summary":"Reviewed.","findings":[]}`)
			}))
			defer srv.Close()
			c := New(webBundleModelHost{})
			c.SetModelsSecret(secretkey.New(filepath.Join(t.TempDir(), "key")))
			sealed, err := c.SealKey("fixture-key")
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithManagedSnapshot(t.Context(), []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{
				Name: "fixture-api", Kind: "api", API: "responses", BaseURL: srv.URL, Model: "gpt-default", Effort: tc.configured,
				Models: []proto.ProviderModel{{ID: "gpt-default", Efforts: []string{"max"}},
					{ID: "gpt-alternate", AllEfforts: []string{"none", "low", "high"}}},
			}, KeySealed: sealed}})
			catalog := c.WebBundleReviewCatalog(ctx, nil)
			machine, run, err := catalog.Select(&extwire.WebBundleReviewerSelection{
				Provider: "launcher.fixture-api", Model: "gpt-alternate", Effort: tc.effort,
			})
			if err != nil || machine != "" {
				t.Fatalf("direct reviewer = %q, %v", machine, err)
			}
			if result := run(ctx, webBundleAPIReviewRun()); result.Verdict != extwire.WebBundlePass {
				t.Fatalf("review result: %+v", result)
			}
		})
	}
}

func webBundleAPIReviewRun() extwire.WebBundleReviewRun {
	contents := []byte("<main>Sealed page.</main>")
	sha := sha256.Sum256(contents)
	snapshot := extwire.PageSnapshot{Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
		Owner: "fixture-owner", Manager: "fixture-manager", ExtensionID: "fixture-extension", PageID: "example",
	}, InstallID: "fixture-install"}, Digest: extwire.PageDigest(strings.Repeat("a", 64)),
		Tier: extwire.WebBundleStatic, Entry: "index.html", ActionContract: extwire.NewPageActionContract(nil),
		Files:    []extwire.PageSnapshotFile{{Path: "index.html", Bytes: len(contents), SHA256: extwire.PageDigest(hex.EncodeToString(sha[:]))}},
		Contents: map[string][]byte{"index.html": contents},
	}
	return extwire.WebBundleReviewRun{Snapshot: snapshot, Job: extwire.WebBundleReviewJob{ExpiresAt: time.Now().Add(time.Minute),
		Binding: extwire.WebBundleReviewBinding{Identity: snapshot.Identity, ActivationID: "active", Digest: snapshot.Digest,
			SessionID: extwire.WebBundleReviewSessionID([10]byte{2}), JobID: "job", RunID: "run"},
	}}
}
