package modelbulk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/modelbulk"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeProvider struct {
	name         string
	isLauncher   bool
	defaultModel string
}

type fakePurpose struct {
	name        string
	parent      assistantwire.ModelPurposeID
	editable    bool
	hasOverride bool
	effective   assistantwire.ModelBindingSummary
	override    assistantwire.ModelBindingSummary
	skipCode    assistantwire.ModelBulkSkipCode
	skipReason  string
}

type fakeHost struct {
	lang            i18n.Lang
	providers       map[assistantwire.ModelProviderID]fakeProvider
	categories      []assistantwire.ModelPurposeID
	subPurposes     []assistantwire.ModelPurposeID
	purposes        map[assistantwire.ModelPurposeID]*fakePurpose
	activeProfileID assistantwire.ModelProfileID
	activeProfile   string
	tiers           []assistantwire.ModelBulkTierSnapshot
	tierSkip        map[assistantwire.ModelTierName]assistantwire.ModelBulkSkipCode
	picks           []assistantwire.ModelConversationPickOverride
	routines        []assistantwire.ModelRoutineOverride

	applyCalls        int
	lastActorKind     string
	lastActorName     string
	lastPurposeWrites []assistantwire.ModelBulkPurposeWrite
	lastTierWrites    []assistantwire.ModelBulkTierWrite
	clearedPicks      []assistantwire.ModelConversationPickOverride
	clearedRoutines   []assistantwire.ModelRoutineOverride
	notifyCalls       int
	lastPublish       bool
	rollbackSeq       int
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		lang: i18n.En,
		providers: map[assistantwire.ModelProviderID]fakeProvider{
			"launcher.claude": {name: "Claude Code", isLauncher: true, defaultModel: "claude-sonnet-4-6"},
			"launcher.codex":  {name: "Codex", isLauncher: true, defaultModel: "gpt-5.4"},
			"launcher.api":    {name: "OpenAI API", isLauncher: false, defaultModel: "gpt-4.1-mini"},
		},
		categories:  []assistantwire.ModelPurposeID{"assistant", "agent.new", "kb", "inbox.triage", "agent.delegate", "translate"},
		subPurposes: []assistantwire.ModelPurposeID{"inbox.agent", "lark.agent", "meeting.room", "meeting.minutes"},
		purposes: map[assistantwire.ModelPurposeID]*fakePurpose{
			"assistant": {
				name: "Conversation defaults", editable: true,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-sonnet-4-6"},
			},
			"agent.new": {
				name: "Agents", editable: true,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-sonnet-4-6"},
			},
			"kb": {
				name: "Processing", editable: true,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.api", ProviderName: "OpenAI API", Model: "gpt-4.1-mini"},
			},
			"inbox.triage": {
				name: "Sorting", editable: true,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.api", ProviderName: "OpenAI API", Model: "gpt-4.1-mini"},
			},
			"agent.delegate": {
				name: "Answering agents' questions", editable: true,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.api", ProviderName: "OpenAI API", Model: "gpt-4.1-mini"},
			},
			"translate": {
				name: "Translation", editable: true,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.api", ProviderName: "OpenAI API", Model: "gpt-4.1-mini"},
			},
			"inbox.agent": {
				name: "AI twin runs", parent: "agent.new", editable: true, hasOverride: true,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-opus-4-6", Effort: "high"},
				override:  assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-opus-4-6", Effort: "high"},
			},
			"lark.agent": {
				name: "Lark /agent", parent: "agent.new", editable: true, hasOverride: false,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-sonnet-4-6"},
			},
			"meeting.room": {
				name: "In-meeting conversation", parent: "assistant", editable: true, hasOverride: false,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-sonnet-4-6"},
			},
			"meeting.minutes": {
				name: "Meeting minutes", parent: "kb", editable: true, hasOverride: true,
				effective: assistantwire.ModelBindingSummary{Provider: "launcher.api", ProviderName: "OpenAI API", Model: "gpt-4.1"},
				override:  assistantwire.ModelBindingSummary{Provider: "launcher.api", ProviderName: "OpenAI API", Model: "gpt-4.1"},
			},
		},
		activeProfileID: "work",
		activeProfile:   "Work",
		tiers: []assistantwire.ModelBulkTierSnapshot{
			{
				Tier: "core", Launcher: "claude",
				Current: assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-opus-4-6"},
			},
			{
				Tier: "dev", Launcher: "claude", MultiCandidate: true,
				Current: assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-sonnet-4-6"},
			},
		},
		tierSkip: map[assistantwire.ModelTierName]assistantwire.ModelBulkSkipCode{},
		picks: []assistantwire.ModelConversationPickOverride{
			{
				SessionID: wireids.SessionID("sess-b"), MachineID: wireids.MachineID("m1"), Title: "Design review",
				Current: assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-opus-4-6"},
			},
			{
				SessionID: wireids.SessionID("sess-a"), MachineID: wireids.MachineID("m1"), Title: "Daily chat", Logical: true,
				Current: assistantwire.ModelBindingSummary{Provider: "launcher.codex", ProviderName: "Codex", Model: "gpt-5.4", Effort: "high"},
			},
		},
		routines: []assistantwire.ModelRoutineOverride{
			{
				TaskID: assistantwire.ScheduledTaskID("rt-1"), Title: "Morning briefing",
				Current: assistantwire.ModelBindingSummary{Provider: "launcher.claude", ProviderName: "Claude Code", Model: "claude-opus-4-6"},
			},
		},
	}
}

func (f *fakeHost) LockModels() func()                       { return func() {} }
func (f *fakeHost) RequestCtxLang(context.Context) i18n.Lang { return f.lang }
func (f *fakeHost) ModelProviderInfo(_ context.Context, id assistantwire.ModelProviderID) (string, bool, string, bool) {
	p, ok := f.providers[id]
	return p.name, p.isLauncher, p.defaultModel, ok
}
func (f *fakeHost) CategoryPurposeIDs() []assistantwire.ModelPurposeID { return f.categories }
func (f *fakeHost) SubPurposeIDs() []assistantwire.ModelPurposeID      { return f.subPurposes }
func (f *fakeHost) PurposeSnapshot(_ context.Context, id assistantwire.ModelPurposeID) (string, assistantwire.ModelPurposeID, bool, bool, assistantwire.ModelBindingSummary, assistantwire.ModelBindingSummary, error) {
	p := f.purposes[id]
	return p.name, p.parent, p.editable, p.hasOverride, p.effective, p.override, nil
}
func (f *fakeHost) ValidatePurposeTarget(_ context.Context, id assistantwire.ModelPurposeID, provider assistantwire.ModelProviderID, model, effort string) (assistantwire.ModelBulkSkipCode, string, error) {
	p := f.purposes[id]
	if p.skipCode != "" {
		return p.skipCode, p.skipReason, nil
	}
	prov := f.providers[provider]
	if !prov.isLauncher && slices.Contains([]assistantwire.ModelPurposeID{"assistant", "agent.new", "inbox.agent", "lark.agent", "meeting.room"}, id) {
		return assistantwire.ModelBulkSkipIncompatible, "Direct API providers cannot run agent conversations.", nil
	}
	if id == "meeting.room" && provider != "launcher.claude" {
		return assistantwire.ModelBulkSkipIncompatible, "In-meeting conversation runs only on Claude Code.", nil
	}
	return "", "", nil
}
func (f *fakeHost) ActiveProfileTiers(context.Context) (assistantwire.ModelProfileID, string, []assistantwire.ModelBulkTierSnapshot, bool, error) {
	if f.activeProfileID == "" {
		return "", "", nil, false, nil
	}
	return f.activeProfileID, f.activeProfile, f.tiers, true, nil
}
func (f *fakeHost) ValidateTierTarget(_ context.Context, tier assistantwire.ModelTierName, _, _, _ string) (assistantwire.ModelBulkSkipCode, string, error) {
	if code := f.tierSkip[tier]; code != "" {
		return code, "Tier incompatible", nil
	}
	return "", "", nil
}
func (f *fakeHost) ListConversationPicks(context.Context) ([]assistantwire.ModelConversationPickOverride, error) {
	return slices.Clone(f.picks), nil
}
func (f *fakeHost) ListRoutineOverrides(context.Context) ([]assistantwire.ModelRoutineOverride, error) {
	return slices.Clone(f.routines), nil
}
func (f *fakeHost) ApplyBulkChanges(_ context.Context, actorKind, actorName string, purposes []assistantwire.ModelBulkPurposeWrite, _ assistantwire.ModelProfileID, tiers []assistantwire.ModelBulkTierWrite) (assistantwire.ModelRollbackID, error) {
	f.applyCalls++
	f.lastActorKind, f.lastActorName = actorKind, actorName
	f.lastPurposeWrites = slices.Clone(purposes)
	f.lastTierWrites = slices.Clone(tiers)
	f.rollbackSeq++
	for _, w := range purposes {
		p := f.purposes[w.PurposeID]
		if w.ClearOverride {
			p.hasOverride = false
			p.override = assistantwire.ModelBindingSummary{}
			if parent, ok := f.purposes[p.parent]; ok {
				p.effective = parent.effective
			}
		} else {
			prov := f.providers[w.Provider]
			m := w.Model
			if m == "" {
				m = prov.defaultModel
			}
			sum := assistantwire.ModelBindingSummary{Provider: w.Provider, ProviderName: prov.name, Model: m, Effort: w.Effort}
			p.hasOverride = true
			p.override = sum
			p.effective = sum
		}
	}
	for _, tw := range tiers {
		for i := range f.tiers {
			if f.tiers[i].Tier == tw.Tier {
				provID := assistantwire.ModelProviderID("launcher." + tw.Launcher)
				f.tiers[i].Launcher = tw.Launcher
				f.tiers[i].MultiCandidate = false
				f.tiers[i].Current = assistantwire.ModelBindingSummary{Provider: provID, ProviderName: f.providers[provID].name, Model: tw.Model, Effort: tw.Effort}
			}
		}
	}
	return assistantwire.ModelRollbackID("rb-1"), nil
}
func (f *fakeHost) ClearConversationPicks(_ context.Context, picks []assistantwire.ModelConversationPickOverride) error {
	f.clearedPicks = slices.Clone(picks)
	f.picks = nil
	return nil
}
func (f *fakeHost) ClearRoutineOverrides(_ context.Context, routines []assistantwire.ModelRoutineOverride) error {
	f.clearedRoutines = slices.Clone(routines)
	f.routines = nil
	return nil
}
func (f *fakeHost) NotifyModelConfigChanged(_ context.Context, publishSnapshot bool) {
	f.notifyCalls++
	f.lastPublish = publishSnapshot
}

type testRoutes struct{ mux *http.ServeMux }

func (t testRoutes) VisitRoute(pattern string, fn http.HandlerFunc) { t.mux.HandleFunc(pattern, fn) }
func (t testRoutes) Install(r seam.Route)                           { r.Accept(t) }

type testAccess struct{}

func (testAccess) Full(r *http.Request) bool {
	role := r.Header.Get(assistantwire.RoleHeader)
	return role == "" || role == "full"
}

type testBodies struct{}

func (testBodies) Write(w http.ResponseWriter, err, bad error) {
	apierr.Write(w, http.StatusBadRequest, bad)
}

type testDefects struct{ t *testing.T }

func (d testDefects) Report(r *http.Request, def defect.Defect) {
	d.t.Errorf("unexpected defect on %s: %v", r.URL.Path, def)
}

func newTestMux(t *testing.T, h *fakeHost) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	reg := seam.NewRegistry(testRoutes{mux}, testAccess{}, testBodies{}, testDefects{t})
	reg.Register(modelbulk.NewModule(modelbulk.New(h)))
	reg.Seal()
	return mux
}

func doJSON(t *testing.T, mux *http.ServeMux, method, path, role, device, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	if device != "" {
		req.Header.Set(assistantwire.DeviceNameHeader, device)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestFullRoleRequiredOnAllBulkEndpoints(t *testing.T) {
	mux := newTestMux(t, newFakeHost())
	cases := [][3]string{
		{http.MethodGet, "/api/v1/model-config/overrides", ""},
		{http.MethodPost, "/api/v1/model-config/switch-all", `{"provider":"launcher.codex","dry_run":true}`},
		{http.MethodPost, "/api/v1/model-config/reset-overrides", `{"dry_run":true,"clear_conversation_picks":true}`},
	}
	for _, tc := range cases {
		for _, role := range []string{"answer", "link", "readonly"} {
			rec := doJSON(t, mux, tc[0], tc[1], role, "", tc[2])
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s role=%s: got %d, want 403 (%s)", tc[0], tc[1], role, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestSwitchAllPreviewApplyAndIdempotency(t *testing.T) {
	h := newFakeHost()
	mux := newTestMux(t, h)

	rec := doJSON(t, mux, http.MethodPost, "/api/v1/model-config/switch-all", "full", "Phone", `{
		"provider": "launcher.codex",
		"model": "gpt-5.4",
		"effort": "high",
		"include_sub_purposes": true,
		"include_tiers": true,
		"clear_conversation_picks": true,
		"clear_routine_overrides": true,
		"dry_run": true
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	var preview assistantwire.ModelSwitchAllResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if !preview.DryRun || preview.Applied {
		t.Fatalf("preview flags: dry_run=%v applied=%v", preview.DryRun, preview.Applied)
	}
	if h.applyCalls != 0 || len(h.clearedPicks) != 0 || len(h.clearedRoutines) != 0 {
		t.Fatalf("dry run must not mutate state")
	}
	if len(preview.Purposes) != 8 {
		t.Fatalf("preview purposes=%d, want 8: %+v", len(preview.Purposes), preview.Purposes)
	}
	if len(preview.Tiers) != 2 {
		t.Fatalf("preview tiers=%d, want 2: %+v", len(preview.Tiers), preview.Tiers)
	}
	if len(preview.Skipped) != 1 || preview.Skipped[0].PurposeID != "meeting.room" || preview.Skipped[0].Code != assistantwire.ModelBulkSkipIncompatible {
		t.Fatalf("preview skipped=%+v, want meeting.room incompatible", preview.Skipped)
	}
	if len(preview.ConversationPicks) != 2 || preview.ConversationPicks[0].SessionID != "sess-a" {
		t.Fatalf("preview picks=%+v", preview.ConversationPicks)
	}
	if len(preview.RoutineOverrides) != 1 || preview.RoutineOverrides[0].TaskID != "rt-1" {
		t.Fatalf("preview routines=%+v", preview.RoutineOverrides)
	}
	if !preview.RollbackAvailable {
		t.Fatalf("expected rollback_available=true")
	}

	rec = doJSON(t, mux, http.MethodPost, "/api/v1/model-config/switch-all", "full", "Phone", `{
		"provider": "launcher.codex",
		"model": "gpt-5.4",
		"effort": "high",
		"include_sub_purposes": true,
		"include_tiers": true,
		"clear_conversation_picks": true,
		"clear_routine_overrides": true,
		"dry_run": false
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status=%d body=%s", rec.Code, rec.Body.String())
	}
	var applied assistantwire.ModelSwitchAllResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &applied); err != nil {
		t.Fatal(err)
	}
	if applied.DryRun || !applied.Applied || applied.RollbackID != "rb-1" || !applied.RollbackAvailable {
		t.Fatalf("applied=%+v", applied)
	}
	if h.applyCalls != 1 || h.lastActorKind != "device" || h.lastActorName != "Phone" {
		t.Fatalf("apply actor/calls: %d %s %s", h.applyCalls, h.lastActorKind, h.lastActorName)
	}
	var clearedSubs []assistantwire.ModelPurposeID
	for _, w := range h.lastPurposeWrites {
		if w.ClearOverride {
			clearedSubs = append(clearedSubs, w.PurposeID)
		}
	}
	if !slices.Equal(clearedSubs, []assistantwire.ModelPurposeID{"inbox.agent", "meeting.minutes"}) {
		t.Fatalf("cleared sub-purposes=%v", clearedSubs)
	}
	if len(h.clearedPicks) != 2 || len(h.clearedRoutines) != 1 || h.notifyCalls != 1 || !h.lastPublish {
		t.Fatalf("override clears / notify mismatch: picks=%d routines=%d notify=%d pub=%v", len(h.clearedPicks), len(h.clearedRoutines), h.notifyCalls, h.lastPublish)
	}

	rec = doJSON(t, mux, http.MethodPost, "/api/v1/model-config/switch-all", "full", "", `{
		"provider": "launcher.codex",
		"model": "gpt-5.4",
		"effort": "high",
		"include_sub_purposes": true,
		"include_tiers": true,
		"dry_run": false
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat status=%d body=%s", rec.Code, rec.Body.String())
	}
	var repeat assistantwire.ModelSwitchAllResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &repeat)
	if repeat.Applied || len(repeat.Purposes) != 0 || len(repeat.Tiers) != 0 || h.applyCalls != 1 {
		t.Fatalf("repeat should be no-op: %+v applyCalls=%d", repeat, h.applyCalls)
	}
}

func TestSwitchAllDirectAPISkipsLaunchersAndTiers(t *testing.T) {
	h := newFakeHost()
	mux := newTestMux(t, h)

	rec := doJSON(t, mux, http.MethodPost, "/api/v1/model-config/switch-all", "full", "", `{
		"provider": "launcher.api",
		"model": "gpt-4.1",
		"include_sub_purposes": false,
		"include_tiers": true,
		"dry_run": true
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out assistantwire.ModelSwitchAllResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Purposes) != 4 {
		t.Fatalf("purposes=%+v, want 4 API categories", out.Purposes)
	}
	var skippedCodes []assistantwire.ModelBulkSkipCode
	for _, s := range out.Skipped {
		skippedCodes = append(skippedCodes, s.Code)
	}
	if !slices.Contains(skippedCodes, assistantwire.ModelBulkSkipIncompatible) || !slices.Contains(skippedCodes, assistantwire.ModelBulkSkipLauncherRequired) {
		t.Fatalf("expected incompatible and launcher_required skips, got %+v", out.Skipped)
	}
}

func TestSwitchAllNoActiveProfileAndSkipCodes(t *testing.T) {
	h := newFakeHost()
	h.activeProfileID = ""
	h.purposes["inbox.triage"].skipCode = assistantwire.ModelBulkSkipTriageInUse
	h.purposes["inbox.triage"].skipReason = "Required by inbox plugin"
	h.purposes["translate"].editable = false
	mux := newTestMux(t, h)

	rec := doJSON(t, mux, http.MethodPost, "/api/v1/model-config/switch-all", "full", "", `{
		"provider": "launcher.codex",
		"model": "gpt-5.4",
		"include_tiers": true,
		"dry_run": true
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out assistantwire.ModelSwitchAllResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	codes := map[assistantwire.ModelBulkSkipCode]bool{}
	for _, s := range out.Skipped {
		codes[s.Code] = true
	}
	for _, want := range []assistantwire.ModelBulkSkipCode{
		assistantwire.ModelBulkSkipNoActiveProfile,
		assistantwire.ModelBulkSkipTriageInUse,
		assistantwire.ModelBulkSkipReadOnly,
	} {
		if !codes[want] {
			t.Fatalf("missing skip code %q in %+v", want, out.Skipped)
		}
	}
}

func TestOverridesAndResetOverrides(t *testing.T) {
	h := newFakeHost()
	mux := newTestMux(t, h)

	rec := doJSON(t, mux, http.MethodGet, "/api/v1/model-config/overrides", "full", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET overrides: %d %s", rec.Code, rec.Body.String())
	}
	var summary assistantwire.ModelOverridesSummary
	_ = json.Unmarshal(rec.Body.Bytes(), &summary)
	if len(summary.ConversationPicks) != 2 || len(summary.RoutineOverrides) != 1 {
		t.Fatalf("unexpected summary: %+v", summary)
	}

	rec = doJSON(t, mux, http.MethodPost, "/api/v1/model-config/reset-overrides", "full", "", `{"clear_conversation_picks":true,"clear_routine_overrides":false,"dry_run":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run reset: %d %s", rec.Code, rec.Body.String())
	}
	var dry assistantwire.ModelResetOverridesResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &dry)
	if !dry.DryRun || dry.Applied || len(dry.ConversationPicks) != 2 || len(dry.RoutineOverrides) != 0 {
		t.Fatalf("unexpected dry-run reset: %+v", dry)
	}

	rec = doJSON(t, mux, http.MethodPost, "/api/v1/model-config/reset-overrides", "full", "", `{"clear_conversation_picks":true,"clear_routine_overrides":false,"dry_run":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply reset: %d %s", rec.Code, rec.Body.String())
	}
	var done assistantwire.ModelResetOverridesResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &done)
	if done.DryRun || !done.Applied || len(done.ConversationPicks) != 2 || len(h.routines) != 1 {
		t.Fatalf("unexpected apply reset: %+v routines=%+v", done, h.routines)
	}
}

func TestValidationAndHelpers(t *testing.T) {
	h := newFakeHost()
	mux := newTestMux(t, h)

	for _, body := range []string{
		`{}`,
		`{"provider":"launcher.missing"}`,
		`{"provider":"launcher.claude","api_key":"secret"}`,
		`{"provider":"launcher.claude"}{"extra":true}`,
		`[]`,
	} {
		rec := doJSON(t, mux, http.MethodPost, "/api/v1/model-config/switch-all", "full", "", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%s: got %d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}

	if got := modelbulk.ClaudeAPIWarning(i18n.En, "https://api.anthropic.com", "sonnet"); got == "" {
		t.Fatalf("expected claude API warning")
	}
	if got := modelbulk.ClaudeAPIWarning(i18n.En, "https://api.openai.com", "gpt-5"); got != "" {
		t.Fatalf("unexpected warning: %q", got)
	}
	models, err := modelbulk.CatalogLookup([]string{" m1 ", "m1", ""}, func(m proto.ProviderModel) proto.ProviderModel {
		m.Name = strings.ToUpper(m.ID)
		return m
	})
	if err != nil || len(models) != 1 || models[0].Name != "M1" {
		t.Fatalf("CatalogLookup: %+v %v", models, err)
	}
	sent, err := modelbulk.ParseCandidatePolicyFields([]byte(`{"tiers":{"core":{"candidate_policy":"ordered"},"dev":{}}}`))
	if err != nil || !sent["core"] || sent["dev"] {
		t.Fatalf("ParseCandidatePolicyFields: %+v %v", sent, err)
	}
}
