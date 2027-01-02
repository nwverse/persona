package secondopinionadapt_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeModelsHost struct {
	models.Host
	base *platformtest.FakeBase
}

func (h fakeModelsHost) Store() platform.Store                         { return h.base.Store() }
func (h fakeModelsHost) Hello(ctx context.Context) assistantwire.Hello { return h.base.Hello(ctx) }
func (h fakeModelsHost) Lang(ctx context.Context) i18n.Lang            { return h.base.Lang(ctx) }
func (h fakeModelsHost) Logf(format string, args ...any)               { h.base.Logf(format, args...) }
func (h fakeModelsHost) DeviceList(ctx context.Context) []assistantwire.Device {
	return h.base.DeviceList(ctx)
}
func (h fakeModelsHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return h.base.Device(ctx, id)
}
func (h fakeModelsHost) DeviceLayer() models.DeviceLayer         { return nil }
func (h fakeModelsHost) PhysicalDeviceLayer() models.DeviceLayer { return nil }
func (h fakeModelsHost) Settings(context.Context) models.SettingsView {
	return models.NewSettingsView("local", "conversation", "local", "claude", "", nil, false)
}

type fakeHost struct {
	mu          sync.Mutex
	settings    map[string][]byte
	binding     assistantwire.ModelBinding
	cfg         ai.Config
	modelsBase  *platformtest.FakeBase
	modelsStore *platformtest.MemStore
	modelsComp  *models.Component
	modelsKey   *secretkey.Box
	sealedKey   string
	plans       map[assistantwire.PlanID]assistantwire.SecondOpinionPlanInput
	decisions   map[wireids.TodoID]assistantwire.SecondOpinionDecisionInput
	worktrees   map[string]assistantwire.SecondOpinionSessionWorktree
	identities  map[string]proto.RepositoryIdentity
	trackedRes  proto.WorktreeReadTrackedResult
	trackedErr  error
	readCalls   int
	events      []db.WorkEvent
	now         time.Time
	loc         *time.Location
}

func newFakeHost(t *testing.T, serverURL string) *fakeHost {
	t.Helper()
	base := platformtest.NewBase(t)
	ms := &platformtest.MemStore{}
	base.SetStore(ms)
	base.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	key := secretkey.New(filepath.Join(t.TempDir(), "models.key"))
	mc := models.New(fakeModelsHost{base: base})
	mc.SetModelsSecret(key)
	sealed, err := mc.SealKey("fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{
		settings:    map[string][]byte{},
		binding:     assistantwire.ModelBinding{Provider: "launcher.reviewer", Model: "review-model"},
		modelsBase:  base,
		modelsStore: ms,
		modelsComp:  mc,
		modelsKey:   key,
		sealedKey:   sealed,
		cfg: ai.Config{
			API:                  "messages",
			BaseURL:              serverURL,
			APIKey:               "fixture-key",
			Model:                "review-model",
			ModelMaxOutputTokens: 4096,
		},
		plans:      map[assistantwire.PlanID]assistantwire.SecondOpinionPlanInput{},
		decisions:  map[wireids.TodoID]assistantwire.SecondOpinionDecisionInput{},
		worktrees:  map[string]assistantwire.SecondOpinionSessionWorktree{},
		identities: map[string]proto.RepositoryIdentity{},
		now:        time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC),
		loc:        time.UTC,
	}
	h.syncModels(t)
	return h
}

func (h *fakeHost) syncModels(t testing.TB) {
	t.Helper()
	ctx := context.Background()
	name := strings.TrimPrefix(h.binding.Provider, "launcher.")
	var launchers []models.StoredLauncher
	if h.cfg.RunLauncher == "" {
		var modelCatalog []proto.ProviderModel
		if h.cfg.ModelMaxOutputTokens > 0 {
			modelCatalog = []proto.ProviderModel{{ID: h.cfg.Model, MaxOutputTokens: h.cfg.ModelMaxOutputTokens}}
		}
		launchers = []models.StoredLauncher{{
			ManagedLauncher: proto.ManagedLauncher{
				Kind:    "api",
				API:     h.cfg.API,
				Name:    name,
				BaseURL: h.cfg.BaseURL,
				Model:   h.cfg.Model,
				Models:  modelCatalog,
			},
			KeySealed: h.sealedKey,
		}}
	}
	if err := h.modelsStore.PutSetting(ctx, models.LaunchersManagedKey, launchers); err != nil {
		t.Fatal(err)
	}
	rec := models.ModelRecord{Revision: 1, Binding: h.binding}
	if err := h.modelsStore.PutSetting(ctx, models.ModelKeyPrefix+models.PurposeReviewPlan, rec); err != nil {
		t.Fatal(err)
	}
	mc := models.New(fakeModelsHost{base: h.modelsBase})
	mc.SetModelsSecret(h.modelsKey)
	h.mu.Lock()
	h.modelsComp = mc
	h.mu.Unlock()
}

func (h *fakeHost) currentModels() *models.Component {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.modelsComp
}

func (h *fakeHost) opts(storeOverride secondopinionadapt.Settings) []secondopinionadapt.Option {
	st := secondopinionadapt.Settings(h)
	if storeOverride != nil {
		st = storeOverride
	}
	return []secondopinionadapt.Option{
		secondopinionadapt.WithCollaborators(
			func() secondopinionadapt.Settings { return st },
			h.currentModels,
			func() ports.Devices { return nil },
			nil,
			h.nodeCall,
		),
		secondopinionadapt.WithClock(func() time.Time { return h.now }),
	}
}

func (h *fakeHost) Setting(_ context.Context, key string, dst any) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, ok := h.settings[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (h *fakeHost) PutSetting(_ context.Context, key string, value any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	h.settings[key] = raw
	return nil
}

func (h *fakeHost) Location(context.Context) *time.Location {
	return h.loc
}

func (h *fakeHost) LoadPlan(_ context.Context, id assistantwire.PlanID, scope *secondopinionadapt.ReviewScope) (assistantwire.SecondOpinionPlanInput, bool, error) {
	p, ok := h.plans[id]
	return p, ok && (scope == nil || scope.Owns("conversation")), nil
}

func (h *fakeHost) LoadDecision(_ context.Context, id wireids.TodoID, scope *secondopinionadapt.ReviewScope) (assistantwire.SecondOpinionDecisionInput, bool, error) {
	d, ok := h.decisions[id]
	return d, ok && (scope == nil || scope.AllowsDecision("conversation", func(machine, session string) bool { return machine == "local" && session == "agent" })), nil
}

func (h *fakeHost) SessionWorktree(_ context.Context, machine wireids.MachineID, session wireids.SessionID) (assistantwire.SecondOpinionSessionWorktree, bool) {
	wt, ok := h.worktrees[string(machine)+":"+string(session)]
	return wt, ok
}

func (h *fakeHost) nodeCall(_ context.Context, _ string, method string, params, out any) error {
	switch method {
	case proto.MethodGitStatus:
		p, _ := params.(proto.GitIdentityParams)
		id, ok := h.identities[p.Cwd]
		if !ok {
			id = proto.RepositoryIdentity{IsRepo: false}
		}
		if dst, ok := out.(*proto.RepositoryIdentity); ok {
			*dst = id
		}
		return nil
	case proto.MethodWorktreeReadTracked:
		h.mu.Lock()
		h.readCalls++
		h.mu.Unlock()
		if dst, ok := out.(*proto.WorktreeReadTrackedResult); ok {
			*dst = h.trackedRes
		}
		return h.trackedErr
	default:
		return fmt.Errorf("unexpected node method %q", method)
	}
}

func (h *fakeHost) RecordWorkEvent(_ context.Context, e db.WorkEvent) {
	h.mu.Lock()
	h.events = append(h.events, e)
	h.mu.Unlock()
}

func TestDecisionAcceptTelemetryPreHashAndClassification(t *testing.T) {
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("", "", "10% first", false); got != assistantwire.SecondOpinionActionApprovedAsIs {
		t.Fatalf("plain accept = %q, want approved_as_is", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("10% first", "", "10% first", false); got != assistantwire.SecondOpinionActionApprovedAsIs {
		t.Fatalf("recommended option = %q, want approved_as_is", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("Everyone now", "", "10% first", false); got != assistantwire.SecondOpinionActionEdited {
		t.Fatalf("non-recommended option = %q, want edited", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("", "not_what_i_asked", "10% first", false); got != assistantwire.SecondOpinionActionRejected {
		t.Fatalf("not_what_i_asked = %q, want rejected", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("", "explain_first", "10% first", false); got != assistantwire.SecondOpinionActionEdited {
		t.Fatalf("explain_first = %q, want edited", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("", "", "10% first", true); got != assistantwire.SecondOpinionActionEdited {
		t.Fatalf("custom answers = %q, want edited", got)
	}

}

func TestDecisionReviewPromptIncludesSupervisionReason(t *testing.T) {
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedBody = string(raw)
		reply := `{"outcome":"no_blocking_found","summary":"Reviewed with supervision reason","findings":[],"uncovered_scope":["runtime not executed"]}`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "review-model",
			"content": []map[string]any{{"type": "text", "text": reply}},
		})
	}))
	defer srv.Close()

	baseDec := assistantwire.SecondOpinionDecisionInput{
		TodoID:      "todo-reason",
		Title:       "Switch retry backoff",
		DirectionID: "dir-1",
		AskedAt:     time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		Question:    "Approve exponential backoff?",
		Reviews: []assistantwire.SecondOpinionDecisionReviewInput{
			{
				Verdict: "needs_user",
				Note:    "Supervisor verified unit tests",
				At:      time.Date(2026, 12, 6, 11, 55, 0, 0, time.UTC),
			},
		},
	}
	withReason := baseDec
	withReason.Reviews = []assistantwire.SecondOpinionDecisionReviewInput{
		{
			Verdict: "needs_user",
			Reason:  "  External billing SLA requires owner sign-off  ",
			Note:    "Supervisor verified unit tests",
			At:      time.Date(2026, 12, 6, 11, 55, 0, 0, time.UTC),
		},
		{
			Verdict: "rework",
			Reason:  "   \t  ",
			Note:    "   ",
			At:      time.Date(2026, 12, 6, 11, 56, 0, 0, time.UTC),
		},
	}

	// Adding or removing supervision Reason must not perturb DecisionContentHash (matches Web's hash).
	if h1, h2 := secondopinionadapt.DecisionContentHash(baseDec), secondopinionadapt.DecisionContentHash(withReason); h1 != h2 {
		t.Fatalf("DecisionContentHash changed when Reason changed: %s != %s", h1, h2)
	}

	h := newFakeHost(t, srv.URL)
	h.decisions["todo-reason"] = withReason
	port := secondopinionadapt.NewClient(h, h.opts(nil)...)
	if _, err := port.RunScopedReview(t.Context(), "local", "conversation", true, wire.ReviewSource{TodoID: "todo-reason"}, reviewRequest(), activeReview); err != nil {
		t.Fatalf("Review: %v", err)
	}
	for _, want := range []string{
		"verdict=needs_user",
		"reason=External billing SLA requires owner sign-off",
		"note=Supervisor verified unit tests",
		"verdict=rework",
	} {
		if !strings.Contains(capturedBody, want) {
			t.Fatalf("decision review prompt missing %q:\n%s", want, capturedBody)
		}
	}
	if strings.Contains(capturedBody, "verdict=rework reason=") || strings.Contains(capturedBody, "verdict=rework note=") {
		t.Fatalf("whitespace-only Reason/Note emitted empty field in prompt:\n%s", capturedBody)
	}
}
