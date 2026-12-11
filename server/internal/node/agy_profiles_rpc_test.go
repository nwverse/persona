package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestAgyProfilesRPC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", agyProfileData(home))
	n := &Node{home: home}
	call := func(method, body string) assistantwire.AgyProfiles {
		t.Helper()
		response, err := n.agyProfilesCall(method, json.RawMessage(body))
		if err != nil {
			t.Fatal(err)
		}
		return response.(assistantwire.AgyProfiles)
	}
	if view := call(assistantwire.AgyProfilesListRPC, "{}"); view.PoolMode != assistantwire.AgyPoolExplicit || len(view.Profiles) != 1 {
		t.Fatalf("initial view: %+v", view)
	}
	if _, err := n.agyProfilesCall(assistantwire.AgyProfilesPatchRPC, json.RawMessage(`{"pool_mode":"pooled"}`)); err == nil {
		t.Fatal("saved a cross-account mode without confirmation")
	}
	if _, err := n.agyProfilesCall(assistantwire.AgyProfilesAddRPC, json.RawMessage(`{"id":"invalid;command"}`)); err == nil {
		t.Fatal("accepted invalid ID")
	}
	if view := call(assistantwire.AgyProfilesPatchRPC, `{"pool_mode":"pooled","confirm_non_isolated":true}`); view.PoolMode != assistantwire.AgyPoolPooled {
		t.Fatalf("mode was not saved: %+v", view)
	}
	if err := os.MkdirAll(filepath.Join(agyProfileData(home), "brain"), 0o700); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(agyProfileData(home), "brain", "artifact")
	writeAgyProfileFixture(t, artifact, "preserve")
	for _, id := range []string{"alpha", "beta"} {
		call(assistantwire.AgyProfilesAddRPC, `{"id":"`+id+`"}`)
		data := agyProfileData(agyProfileHome(home, id))
		writeAgyProfileFixture(t, filepath.Join(data, agyProfileToken),
			`{"id_token_email":"fixture`+"@"+`example.test","refresh_token":"secret-marker-`+id+`"}`)
		writeAgyProfileFixture(t, filepath.Join(data, "conversation_summaries.db"), "private")
	}
	view := call(assistantwire.AgyProfilesPatchRPC, `{"id":"beta","display_name":"Work","enabled":false}`)
	beta := view.Profiles[2]
	if beta.Enabled == nil || *beta.Enabled || beta.SignedIn == nil || !*beta.SignedIn ||
		beta.DuplicateOf != "agy@alpha" || beta.DisplayName != "Work" || !strings.HasSuffix(beta.HeadlessLoginCommand, "beta --no-browser") {
		t.Fatalf("unexpected profile: %+v", beta)
	}
	wire, err := json.Marshal(view)
	if err != nil || strings.Contains(string(wire), "example.test") || strings.Contains(string(wire), "secret-marker") {
		t.Fatalf("credential material escaped: %q, %v", wire, err)
	}
	view = call(assistantwire.AgyProfilesDeleteRPC, `{"id":"alpha"}`)
	if len(view.Profiles) != 2 || view.Profiles[1].DuplicateOf != "" {
		t.Fatalf("deleted profile stayed visible: %+v", view.Profiles)
	}
	data := agyProfileData(agyProfileHome(home, "alpha"))
	for _, name := range []string{agyProfileToken, "conversation_summaries.db"} {
		if _, err := os.Stat(filepath.Join(data, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was not cleared: %v", name, err)
		}
	}
	if got, err := os.ReadFile(artifact); err != nil || string(got) != "preserve" {
		t.Fatalf("shared artifact was affected: %q, %v", got, err)
	}
}
