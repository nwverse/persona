//go:build !assistant_shard || assistant_models

package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

type testModelRole struct {
	models.ModelTier
	BuiltIn   bool `json:"built_in"`
	Inherited bool `json:"inherited"`
}

type testModelRoles struct {
	Revision int64                    `json:"revision"`
	Roles    map[string]testModelRole `json:"roles"`
}

func readTestModelRoles(t *testing.T, s *Service) testModelRoles {
	t.Helper()
	response := request(s, http.MethodGet, "/api/v1/model-roles", "")
	var view testModelRoles
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil {
		t.Fatalf("read roles: %d %s", response.Code, response.Body.String())
	}
	return view
}

func TestStandaloneModelRolesAndProfiles(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := t.Context()
	catalog := readTestModelRoles(t, s)
	for _, id := range []string{"fast", "daily", "dev", "review", "writing", "supervise"} {
		role, ok := catalog.Roles[id]
		if !ok || role.Launcher == "" || role.DisplayName == "" || role.Description == "" {
			t.Errorf("missing default role %q in %+v", id, catalog.Roles)
		}
	}
	if len(catalog.Roles) != 6 || !catalog.Roles["supervise"].BuiltIn || !catalog.Roles["supervise"].Inherited {
		t.Fatalf("initial roles: %+v", catalog)
	}

	desc := strings.Repeat("界", 500) // i18n-ignore: a multibyte limit fixture
	const prompt = "Check the test results first."
	body := fmt.Sprintf(`{"revision":%d,"display_name":"Verifier","description":%q,"launcher":"claude","model":"new-model","speed":"fast","prompt":%q}`, catalog.Revision, desc, prompt)
	path := "/api/v1/model-roles/0-verify"
	if response := request(s, http.MethodPut, path, body); response.Code != 200 {
		t.Fatalf("save role: %d %s", response.Code, response.Body.String())
	}
	if response := request(s, http.MethodPut, path, body); response.Code != 409 {
		t.Fatalf("stale role write: %d %s", response.Code, response.Body.String())
	}
	pick, err := s.models().PickTierCandidate(ctx, "0-verify", models.TierFacts{})
	if err != nil || pick.Tier.Model != "new-model" || pick.Tier.Speed != "fast" || pick.Tier.Prompt != prompt || pick.Tier.Description != desc {
		t.Fatalf("standalone dispatch pick: %+v, %v", pick, err)
	}

	response := request(s, http.MethodPut, "/api/v1/model-profiles/custom", `{"revision":0,"name":"Custom","capture":true}`)
	if response.Code != 200 {
		t.Fatalf("capture roles: %d %s", response.Code, response.Body.String())
	}
	captured := profilesOf(t, s).Profiles[0].Tiers
	if captured["0-verify"].Prompt != prompt || captured["supervise"].Launcher != "" {
		t.Fatalf("captured tiers: %+v", captured)
	}
	response = request(s, http.MethodPut, "/api/v1/model-profiles/custom", `{"revision":1,"name":"Custom","tiers":{"0-verify":{"launcher":"claude","model":"profile-model"}}}`)
	if response.Code != 200 {
		t.Fatalf("legacy profile edit: %d %s", response.Code, response.Body.String())
	}
	catalog = readTestModelRoles(t, s)
	if response := request(s, http.MethodPost, "/api/v1/model-profiles/custom/apply", ""); response.Code != 200 {
		t.Fatalf("apply role profile: %d %s", response.Code, response.Body.String())
	}
	active := readTestModelRoles(t, s)
	if active.Revision <= catalog.Revision || active.Roles["0-verify"].Model != "profile-model" ||
		active.Roles["0-verify"].Prompt != prompt || active.Roles["0-verify"].DisplayName != "Verifier" || len(active.Roles) != 2 {
		t.Fatalf("profile roles: %+v", active)
	}
	if response := request(s, http.MethodPost, "/api/v1/model-profiles/rollback", ""); response.Code != 200 {
		t.Fatalf("rollback: %d %s", response.Code, response.Body.String())
	}
	catalog = readTestModelRoles(t, s)
	if catalog.Roles["0-verify"].Model != "new-model" {
		t.Fatalf("rollback role catalog: %+v", catalog)
	}
	if response := request(s, http.MethodDelete, fmt.Sprintf("/api/v1/model-roles/fast?revision=%d", catalog.Revision), ""); response.Code != 200 {
		t.Fatalf("remove default role: %d %s", response.Code, response.Body.String())
	}
	if _, ok := readTestModelRoles(t, s).Roles["fast"]; ok {
		t.Fatal("deleted default role reappeared")
	}
}

func TestSupervisionRoleUsesOnePurposeBinding(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := t.Context()
	catalog := readTestModelRoles(t, s)
	path := "/api/v1/model-roles/supervise"
	body := fmt.Sprintf(`{"revision":%d,"launcher":"claude","model":"supervision-model","prompt":"Look for missing evidence."}`, catalog.Revision)
	response := request(s, http.MethodPut, path, body)
	if response.Code != 200 {
		t.Fatalf("edit built-in role: %d %s", response.Code, response.Body.String())
	}
	stored, err := s.models().ModelRecord(ctx, models.PurposeSupervise)
	if err != nil || stored.Binding.Model != "supervision-model" {
		t.Fatalf("role did not save its purpose: %+v, %v", stored, err)
	}
	response = request(s, http.MethodPatch, "/api/v1/model-config/purposes/assistant.supervise",
		fmt.Sprintf(`{"revision":%d,"model":"from-purpose"}`, stored.Revision))
	if response.Code != 200 {
		t.Fatalf("edit purpose: %d %s", response.Code, response.Body.String())
	}
	catalog = readTestModelRoles(t, s)
	if got := catalog.Roles["supervise"]; got.Model != "from-purpose" || got.Prompt != "Look for missing evidence." || got.Inherited {
		t.Fatalf("edited purpose role: %+v", got)
	}
	if response := request(s, http.MethodDelete, fmt.Sprintf("%s?revision=%d", path, catalog.Revision), ""); response.Code != 400 {
		t.Fatalf("deleted built-in role: %d %s", response.Code, response.Body.String())
	}
	if response := request(s, http.MethodPut, path, fmt.Sprintf(`{"revision":%d,"inherit":true,"prompt":"Look for missing evidence."}`, catalog.Revision)); response.Code != 200 {
		t.Fatalf("restore inheritance: %d %s", response.Code, response.Body.String())
	}
	if got := readTestModelRoles(t, s).Roles["supervise"]; !got.Inherited || got.Model == "from-purpose" || got.Prompt != "Look for missing evidence." {
		t.Fatalf("restored built-in role: %+v", got)
	}
}

func TestSettingsEditsStandaloneRole(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := t.Context()
	proposal, err := s.setModelTiers(ctx, json.RawMessage(`{"tier":"writing","model":"draft-model","prompt":"Start with an outline."}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proposal.apply(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readTestModelRoles(t, s).Roles["writing"]; got.Model != "draft-model" || got.Prompt != "Start with an outline." {
		t.Fatalf("standalone setting did not update the role: %+v", got)
	}
}
