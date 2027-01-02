package models

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A launcher check whose default model cannot be routed blocks that model, not the launcher: the check's own
// default (a start naming no model) and the failing model stay refused, an explicit other model and its preset start,
// and a channel failure still blocks every model (#35897). The models are compared as given: no alias mapping is
// configured, so this holds apart from how a stale display name would be normalized (#35881).
func TestModelRouteCheckBlocksOnlyItsModel(t *testing.T) {
	const (
		stale = "Gemini 4 Neon (Medium)"
		high  = "gemini-4-neon-high"
	)
	ctx := t.Context()
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "agy"})
	h.settings.collaborationRoles = false
	putRoleLaunchProfile(t, h, map[string]ModelTier{
		"high":   {Launcher: "agy", Model: high, Effort: "high"},
		"medium": {Launcher: "agy", Model: stale},
	})
	routeFail := HealthResult{Agent: "agy", Err: "Unknown model ID: " + stale, Source: HealthSourceCheck}
	c.RecordHealth(ctx, "box", "agy", routeFail)
	rec := c.RecordHealth(ctx, "box", "agy", routeFail)
	if rec.Kind != ErrKindModelRoute || rec.Fails != 2 || rec.RouteModel != stale {
		t.Fatalf("the check's record must name its unroutable model: %+v", rec)
	}

	resolve := func(model string) error {
		t.Helper()
		_, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{
			Draft:      assistantwire.LaunchDraftInput{Machine: "box", Launcher: "agy", Model: model},
			DraftFn:    launchadapt.DraftFromAgentStart,
			EntryPoint: "agent_start",
			Caller:     assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		return err
	}
	refusedUnhealthy := func(model string) {
		t.Helper()
		err := resolve(model)
		if refusal, ok := errors.AsType[*assistantwire.LaunchRefusalError](err); !ok || refusal.Code != assistantwire.LaunchFailChannelUnavailable {
			t.Fatalf("a start with model %q must be refused as unavailable, got %v", model, err)
		}
	}
	presets := func() map[string]bool {
		t.Helper()
		list, err := c.MachinePresets(ctx, "box", "")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, p := range list {
			out[p.Name] = p.Unavailable
		}
		return out
	}

	if r, bad := c.LauncherUnusable(ctx, "box", "agy"); bad || r.UnusableForDispatch() {
		t.Fatalf("a model_route failure must not mark the whole channel unusable: %+v", r)
	}
	if _, bad := c.LauncherUnusableFor(ctx, "box", "agy", high); bad {
		t.Fatal("an explicit other model must not be blocked by the default model's route failure")
	}
	if _, bad := c.LauncherUnusableFor(ctx, "box", "agy", stale); !bad {
		t.Fatal("the model that failed to route must stay blocked")
	}
	if _, bad := c.LauncherUnusableNowFor(ctx, "box", "agy", high); bad {
		t.Fatal("the dispatch gate refused an explicit other model")
	}
	if err := resolve(high); err != nil {
		t.Fatalf("an explicit High start must resolve: %v", err)
	}
	// The stale display name is no model id a draft takes; the default start keeps its gate.
	refusedUnhealthy("")
	if got := presets(); got["high"] || !got["medium"] {
		t.Fatalf("only the failing model's preset may be unavailable: %v", got)
	}

	// A second, different model that cannot be routed stays model-scoped too; it
	// never widens to a whole-channel block.
	rec = c.RecordHealth(ctx, "box", "agy", HealthResult{Agent: "agy", Err: "Unknown model ID: gemini-4-carbon", Source: HealthSourceStart})
	if rec.Kind != ErrKindModelRoute || rec.RouteModel != "gemini-4-carbon" || rec.RouteWide {
		t.Fatalf("a second unroutable model must stay in its own model domain: %+v", rec)
	}
	if _, bad := c.LauncherUnusableFor(ctx, "box", "agy", high); bad {
		t.Fatal("a second model route failure blocked an unrelated healthy model")
	}

	// A channel failure blocks every model.
	c.RecordHealth(ctx, "box", "agy", HealthResult{Ok: true, Agent: "agy", Model: high, Source: HealthSourceCheck})
	rec = c.RecordHealth(ctx, "box", "agy", HealthResult{Agent: "agy", Err: "authentication failed: invalid credentials", Kind: ErrKindAuth, Source: HealthSourceCheck})
	if rec.Kind != ErrKindAuth || rec.RouteModel != "" {
		t.Fatalf("a channel failure must not name a model: %+v", rec)
	}
	if _, bad := c.LauncherUnusableFor(ctx, "box", "agy", high); !bad {
		t.Fatal("a channel failure must block an explicit model")
	}
	refusedUnhealthy(high)
	if got := presets(); !got["high"] || !got["medium"] {
		t.Fatalf("a channel failure must mark every preset unavailable: %v", got)
	}
}

func TestFailedRouteModel(t *testing.T) {
	for _, tc := range []struct{ model, err, want string }{
		{"", "Unknown model ID: Gemini 4 Neon (Medium)", "Gemini 4 Neon (Medium)"},
		{"", "agy: unknown model id: 'gemini-x'.\nsee logs", "gemini-x"},
		{"gemini-4-neon-high", "Unknown model ID: something else", "gemini-4-neon-high"},
		{"", "model route failed", ""},
		// #35918 review: the words after the id are no part of it, and words that may be are no id for certain.
		{"", "Unknown model ID: gemini-x. see logs", "gemini-x"},
		{"", "Unknown model ID: gemini-x\nsee logs", "gemini-x"},
		{"", "Unknown model ID: \"gemini 4 neon\" (see logs)", "gemini 4 neon"},
		{"", "Unknown model ID: gemini-x see logs", ""},
		{"", "Unknown model ID: 'gemini-x", ""},
	} {
		if got := failedRouteModel(tc.model, tc.err); got != tc.want {
			t.Errorf("failedRouteModel(%q, %q) = %q, want %q", tc.model, tc.err, got, tc.want)
		}
	}
}

// The record reads the model from the raw error, not the one-line summary it keeps: the summary joins the error with
// the next line of detail, which read as part of the id and let the failing model through (#35918 review).
func TestModelRouteRecordIgnoresTrailingDetail(t *testing.T) {
	ctx := t.Context()
	c, _ := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "agy"})
	fail := HealthResult{Agent: "agy", Err: "Unknown model ID: gemini-x\nsee logs", Source: HealthSourceCheck}
	c.RecordHealth(ctx, "box", "agy", fail)
	rec := c.RecordHealth(ctx, "box", "agy", fail)
	if rec.Kind != ErrKindModelRoute || rec.RouteModel != "gemini-x" {
		t.Fatalf("the record must name the id alone: %+v", rec)
	}
	if _, bad := c.LauncherUnusableFor(ctx, "box", "agy", "gemini-x"); !bad {
		t.Fatal("the model that failed to route was let through")
	}
	if _, bad := c.LauncherUnusableFor(ctx, "box", "agy", "gemini-y"); bad {
		t.Fatal("another model was blocked")
	}

	// Words that may or may not belong to the id: the failure is the launcher's.
	c2, _ := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "agy"})
	uncertain := HealthResult{Agent: "agy", Err: "Unknown model ID: gemini-x see logs", Source: HealthSourceCheck}
	c2.RecordHealth(ctx, "box", "agy", uncertain)
	rec = c2.RecordHealth(ctx, "box", "agy", uncertain)
	if rec.Kind != ErrKindModelRoute || rec.RouteModel != "" || rec.RouteWide {
		t.Fatalf("an uncertain id must stay unattributed and never widen: %+v", rec)
	}
	if _, bad := c2.LauncherUnusableFor(ctx, "box", "agy", "gemini-x"); bad {
		t.Fatal("an unattributed model_route failure blocked an explicit sibling model")
	}
	if _, bad := c2.LauncherUnusableFor(ctx, "box", "agy", ""); !bad {
		t.Fatal("an unattributed model_route failure must keep the default gate")
	}
}

// A model_route failure never widens to a whole-channel block: each failure
// stays scoped to the model it names (#35918 review plus fault-domain isolation).
func TestModelRouteWideBlockIsSticky(t *testing.T) {
	ctx := t.Context()
	routeFail := func(model string) HealthResult {
		return HealthResult{Agent: "agy", Err: "Unknown model ID: " + model, Source: HealthSourceCheck}
	}
	for _, tc := range []struct {
		name  string
		first HealthResult
	}{
		{"two different models", routeFail("gemini-a")},
		{"a failure naming no model", HealthResult{Agent: "agy", Err: "agy: model route failed", Kind: ErrKindModelRoute, Source: HealthSourceCheck}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "agy"})
			c.RecordHealth(ctx, "box", "agy", tc.first)
			rec := c.RecordHealth(ctx, "box", "agy", routeFail("gemini-b"))
			if rec.Kind != ErrKindModelRoute || rec.RouteModel != "gemini-b" || rec.RouteWide {
				t.Fatalf("a later failure must stay scoped to its own model: %+v", rec)
			}
			for range 2 {
				rec = c.RecordHealth(ctx, "box", "agy", routeFail("gemini-b"))
			}
			if rec.Kind != ErrKindModelRoute || rec.RouteModel != "gemini-b" || rec.RouteWide {
				t.Fatalf("a repeated failure widened the block: %+v", rec)
			}
			if _, bad := c.LauncherUnusableFor(ctx, "box", "agy", "gemini-b"); !bad {
				t.Fatal("gemini-b became usable while its own route failure stands")
			}
			for _, m := range []string{"gemini-a", "gemini-c"} {
				if _, bad := c.LauncherUnusableFor(ctx, "box", "agy", m); bad {
					t.Fatalf("%s was blocked by another model's route failure", m)
				}
			}

			// A passing check ends the run: the next failure again stands against its model only.
			c.RecordHealth(ctx, "box", "agy", HealthResult{Ok: true, Agent: "agy", Model: "gemini-a", Source: HealthSourceCheck})
			rec = c.RecordHealth(ctx, "box", "agy", routeFail("gemini-b"))
			if rec.RouteModel != "gemini-b" || rec.RouteWide {
				t.Fatalf("after a pass, a failure must name its model again: %+v", rec)
			}
		})
	}
}

// Incident reproduction: a single unconfigured model's deterministic 400
// ("Model route not found for caller") must never take down the whole channel
// or its healthy sibling models.
func TestModelRouteIncidentIsolatesSiblingDevModels(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	const channel = "isoline-claude"
	const badModel = "claude-opus-5-5"
	siblings := []string{"deepseek-v4.1-flash-1214", "auto_model/sprout-beta"}
	if err := s.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{
			Name: channel, Agent: "claude", BaseURL: "https://gw.example", Model: badModel,
			Models: []proto.ProviderModel{{ID: badModel}, {ID: siblings[0]}, {ID: siblings[1]}},
		},
		Share: "all",
	}}); err != nil {
		t.Fatal(err)
	}
	f.launcherList = append(f.launcherList, proto.Launcher{Name: channel, Source: "persona", Agent: "claude"})

	rec := s.RecordHealth(ctx, "l4", channel, HealthResult{
		Agent: "claude", Model: badModel, Kind: ErrKindModelRoute,
		Err: "API Error: 400 Model route not found for caller", Source: HealthSourceCheck,
	})
	if rec.Kind != ErrKindModelRoute || rec.RouteModel != badModel || rec.RouteWide {
		t.Fatalf("route failure not scoped to its model: %+v", rec)
	}
	if !rec.Failing() || rec.Unusable() || rec.UnusableForDispatch() {
		t.Fatalf("single-model route failure marked the channel unusable: %+v", rec)
	}
	if _, bad := s.LauncherUnusableFor(ctx, "l4", channel, badModel); !bad {
		t.Fatal("the failing model must stay blocked")
	}
	for _, sibling := range siblings {
		if _, bad := s.LauncherUnusableFor(ctx, "l4", channel, sibling); bad {
			t.Fatalf("healthy sibling %q was blocked by another model's route failure", sibling)
		}
		if _, bad := s.LauncherUnusableNowFor(ctx, "l4", channel, sibling); bad {
			t.Fatalf("dispatch gate blocked healthy sibling %q", sibling)
		}
		if _, bad := s.candidateHealth(ctx, "l4", channel, "", sibling); bad {
			t.Fatalf("candidate health blocked healthy sibling %q", sibling)
		}
	}
	if _, bad := s.candidateHealth(ctx, "l4", channel, "", badModel); !bad {
		t.Fatal("candidate health admitted the failing model")
	}
	shown, left := s.WithHealth(ctx, "l4", []assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{Name: channel, Source: "persona", Agent: "claude"}}}, "")
	if len(left) != 0 || len(shown) != 1 || shown[0].Health == nil || shown[0].Health.Kind != ErrKindModelRoute {
		t.Fatalf("WithHealth hid or dropped the channel: shown=%+v left=%+v", shown, left)
	}
	list := []TierCandidate{
		{Channel: channel, Launcher: channel, Model: badModel},
		{Channel: channel, Launcher: channel, Model: siblings[0]},
		{Channel: "other-channel", Launcher: "other", Model: siblings[1]},
	}
	checks := []TierCandidateCheck{
		{Launcher: channel, Model: badModel, Available: false, modelRoute: true},
		{Launcher: channel, Model: siblings[0], Available: true},
		{Launcher: "other", Model: siblings[1], Available: true},
	}
	if got := preferSameChannelFallback(list, checks); got != 1 {
		t.Fatalf("same-channel fallback index = %d, want 1", got)
	}
	if got := tierCandidateChannel(list[0]); got != channel {
		t.Fatalf("tierCandidateChannel = %q, want %q", got, channel)
	}
}

func TestManagedProbeModelResolutionNeverEmpty(t *testing.T) {
	for _, tc := range []struct {
		name      string
		managed   proto.ManagedLauncher
		requested []string
		profiles  *ModelProfiles
		state     string
		rows      []proto.AgentModel
		wantModel string
		wantSkip  bool
	}{
		{
			name:      "explicit requested model",
			managed:   proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example", Model: "claude-sonnet-4-5"},
			requested: []string{"claude-opus-5-5"},
			wantModel: "claude-opus-5-5",
		},
		{
			name:      "managed default model",
			managed:   proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example", Model: "claude-sonnet-4-5"},
			wantModel: "claude-sonnet-4-5",
		},
		{
			name:    "active role-bound model",
			managed: proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example"},
			profiles: &ModelProfiles{Revision: 1, Profiles: []ModelProfile{{
				ID: "p1", Name: "P1",
				Tiers: map[string]ModelTier{"dev": {Candidates: []TierCandidate{{Launcher: "gw", Model: "deepseek-v4.1-flash-1214"}}}},
			}}},
			state:     "p1",
			wantModel: "deepseek-v4.1-flash-1214",
		},
		{
			name:      "catalog-confirmed chat model",
			managed:   proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example"},
			rows:      []proto.AgentModel{{ID: "auto_model/sprout-beta", Default: true}},
			wantModel: "auto_model/sprout-beta",
		},
		{
			name:     "no safe deterministic model skips",
			managed:  proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example"},
			wantSkip: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			ctx := t.Context()
			if err := s.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{ManagedLauncher: tc.managed, Share: "all"}}); err != nil {
				t.Fatal(err)
			}
			f.launcherList = append(f.launcherList, proto.Launcher{Name: "gw", Source: "persona", Agent: "claude"})
			if tc.profiles != nil {
				if err := s.PutSetting(ctx, ModelProfilesKey, *tc.profiles); err != nil {
					t.Fatal(err)
				}
			}
			if tc.state != "" {
				if err := s.PutSetting(ctx, ModelProfileStateKey, ModelProfileState{Active: tc.state}); err != nil {
					t.Fatal(err)
				}
			}
			if len(tc.rows) > 0 {
				s.CacheLauncherModelRows(ctx, "l4", "gw", tc.rows)
			}
			var mu sync.Mutex
			var asked []string
			f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, raw json.RawMessage) (any, error) {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				model, _ := p["model"].(string)
				mu.Lock()
				asked = append(asked, model)
				mu.Unlock()
				return proto.LauncherCheck{OK: true, Agent: "claude", Model: model}, nil
			})
			res, ok := s.ProbeLauncherHealth(ctx, "l4", "gw", tc.requested...)
			if !ok {
				t.Fatal("probe did not return a result")
			}
			if tc.wantSkip {
				if !res.probeSkipped {
					t.Fatalf("probe was not skipped: %+v", res)
				}
				mu.Lock()
				got := append([]string(nil), asked...)
				mu.Unlock()
				if len(got) != 0 {
					t.Fatalf("skipped probe sent model(s) %v", got)
				}
				return
			}
			mu.Lock()
			got := append([]string(nil), asked...)
			mu.Unlock()
			if len(got) != 1 || got[0] != tc.wantModel || got[0] == "" {
				t.Fatalf("probe models = %v, want [%s]", got, tc.wantModel)
			}
		})
	}
}

func TestDeterministic4xxZeroRetryStormSingleFlight(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var probes atomic.Int32
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
		probes.Add(1)
		once.Do(func() { close(entered) })
		<-release
		return proto.LauncherCheck{Agent: "claude", Error: "API Error: 401 invalid api key"}, nil
	})
	s.RecordHealth(ctx, "l4", "work", HealthResult{Agent: "claude", Kind: ErrKindAuth, Err: "API Error: 401 invalid api key", Source: HealthSourceCheck})

	const callers = 4
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = s.LauncherUnusableNow(ctx, "l4", "work")
		}()
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("on-demand probe did not start")
	}
	close(release)
	wg.Wait()
	if n := probes.Load(); n != 1 {
		t.Fatalf("concurrent callers ran %d probes, want 1", n)
	}
	key := HealthKey("l4", "work")
	s.health.Mu.Lock()
	failures := s.health.RecheckFailures[key]
	s.health.Mu.Unlock()
	if failures != 1 {
		t.Fatalf("deterministic failures = %d, want 1", failures)
	}
	if _, bad := s.LauncherUnusableNow(ctx, "l4", "work"); !bad || probes.Load() != 1 {
		t.Fatalf("immediate retry ran: probes=%d", probes.Load())
	}
	for _, tc := range []struct {
		age     time.Duration
		want    int32
		failure int
	}{
		{61 * time.Second, 2, 2},  // 60s backoff elapsed: one more probe
		{61 * time.Second, 2, 2},  // 120s backoff not elapsed yet: no probe
		{121 * time.Second, 3, 3}, // 120s backoff elapsed: one more probe
	} {
		s.health.Mu.Lock()
		s.health.RecheckAt[key] = time.Now().Add(-tc.age)
		s.health.Mu.Unlock()
		_, _ = s.LauncherUnusableNow(ctx, "l4", "work")
		if probes.Load() != tc.want {
			t.Fatalf("after age %s probes = %d, want %d", tc.age, probes.Load(), tc.want)
		}
		s.health.Mu.Lock()
		failures = s.health.RecheckFailures[key]
		s.health.Mu.Unlock()
		if failures != tc.failure {
			t.Fatalf("after age %s failures = %d, want %d", tc.age, failures, tc.failure)
		}
	}
	for _, tc := range []struct {
		kind string
		want bool
	}{
		{ErrKindAuth, true}, {ErrKindCLIOutdated, true}, {ErrKindModelRoute, true}, {ErrKindNotLoggedIn, true},
		{ErrKindTimeout, false}, {ErrKindUsageLimit, false}, {ErrKindOther, false},
	} {
		if got := deterministicNonQuotaKind(tc.kind); got != tc.want {
			t.Fatalf("deterministicNonQuotaKind(%q) = %v, want %v", tc.kind, got, tc.want)
		}
	}
}

func TestPassiveSuccessMonotonicRecovery(t *testing.T) {
	t.Run("in-flight probe failure cannot roll back newer session success", func(t *testing.T) {
		s, f := launcherHealthHub(t)
		ctx := t.Context()
		entered := make(chan struct{})
		release := make(chan struct{})
		f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
			close(entered)
			<-release
			return proto.LauncherCheck{Agent: "claude", Error: "API Error: 401 invalid api key"}, nil
		})
		s.RecordHealth(ctx, "l4", "work", HealthResult{Err: "API Error: 401 invalid api key", Kind: ErrKindAuth, Source: HealthSourceCheck, At: time.Now().Add(-time.Minute)})
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = s.RecheckLauncherIf(ctx, "l4", "work", 0, func(r LauncherHealth) bool { return r.Failing() })
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("in-flight probe did not start")
		}
		okRec := s.RecordHealth(ctx, "l4", "work", HealthResult{Ok: true, Source: HealthSourceSession, Model: "m", At: time.Now().Add(time.Second)})
		if okRec.State != HealthOK {
			t.Fatalf("session success did not clear stale failure: %+v", okRec)
		}
		close(release)
		<-done
		if r := healthState(s, "l4", "work"); r.State != HealthOK || r.Kind != "" {
			t.Fatalf("older in-flight probe rolled back newer success: %+v", r)
		}
	})

	t.Run("newer session success clears stale failure despite stale observed", func(t *testing.T) {
		s, _ := launcherHealthHub(t)
		ctx := t.Context()
		now := time.Now()
		s.RecordHealth(ctx, "l4", "work", HealthResult{Err: "TLS EOF", Kind: ErrKindTimeout, Source: HealthSourceCheck, At: now.Add(-2 * time.Minute)})
		observed := healthState(s, "l4", "work")
		s.RecordHealth(ctx, "l4", "work", HealthResult{Err: "TLS EOF", Kind: ErrKindTimeout, Source: HealthSourceCheck, At: now.Add(-time.Minute)})
		rec := s.RecordHealth(ctx, "l4", "work", HealthResult{Ok: true, Source: HealthSourceSession, Model: "m", At: now, Observed: &observed})
		if rec.State != HealthOK {
			t.Fatalf("newer session success did not clear stale failure: %+v", rec)
		}
	})

	t.Run("older probe failure cannot roll back newer pass", func(t *testing.T) {
		s, _ := launcherHealthHub(t)
		ctx := t.Context()
		now := time.Now()
		s.RecordHealth(ctx, "l4", "work", HealthResult{Ok: true, Source: HealthSourceCheck, At: now})
		rec := s.RecordHealth(ctx, "l4", "work", HealthResult{Err: "TLS EOF", Kind: ErrKindTimeout, Source: HealthSourceCheck, At: now.Add(-time.Minute)})
		if rec.State != HealthOK {
			t.Fatalf("older probe failure rolled back newer pass: %+v", rec)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		s, _ := launcherHealthHub(t)
		ctx := t.Context()
		base := time.Now().Add(-time.Hour)
		n := rapid.IntRange(1, 6).Draw(rt, "events")
		events := make([]bool, n) // true: session success
		perm := rapid.Permutation(slices.Collect(func(yield func(int) bool) {
			for i := range n {
				if !yield(i) {
					return
				}
			}
		})).Draw(rt, "perm")
		for i := range events {
			events[i] = rapid.Bool().Draw(rt, "ok")
		}
		for _, idx := range perm {
			at := base.Add(time.Duration(idx) * time.Minute)
			if events[idx] {
				s.RecordHealth(ctx, "l4", "work", HealthResult{Ok: true, Source: HealthSourceSession, Model: "m", At: at})
			} else {
				s.RecordHealth(ctx, "l4", "work", HealthResult{Err: "TLS EOF", Kind: ErrKindTimeout, Source: HealthSourceCheck, At: at})
			}
		}
		wantOK := events[n-1]
		if got := healthState(s, "l4", "work"); (got.State == HealthOK) != wantOK {
			rt.Fatalf("events=%v perm=%v final=%+v wantOK=%v", events, perm, got, wantOK)
		}
	})
}

func TestModelRouteSessionSuccessRequiresMatchingModel(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	now := time.Now()
	rec := s.RecordHealth(ctx, "l4", "work", HealthResult{
		Agent: "claude", Model: "model-a", Kind: ErrKindModelRoute,
		Err: "API Error: 400 Model route not found for caller", Source: HealthSourceCheck, At: now.Add(-time.Minute),
	})
	if rec.Kind != ErrKindModelRoute || rec.RouteModel != "model-a" {
		t.Fatalf("setup route record: %+v", rec)
	}
	// A sibling model's clean session must not clear the failed route model.
	s.recordSessionSuccessHealth(ctx, "l4", proto.Session{
		Launcher: "work", Agent: "claude", Model: "model-b", UpdatedAt: now.Add(time.Second),
	})
	if got := healthState(s, "l4", "work"); got.Kind != ErrKindModelRoute || got.RouteModel != "model-a" {
		t.Fatalf("sibling session success cleared model_route: %+v", got)
	}
	// Matching model evidence clears it.
	s.recordSessionSuccessHealth(ctx, "l4", proto.Session{
		Launcher: "work", Agent: "claude", Model: "model-a", UpdatedAt: now.Add(2 * time.Second),
	})
	if got := healthState(s, "l4", "work"); got.State != HealthOK || got.Kind != "" {
		t.Fatalf("matching session success did not clear model_route: %+v", got)
	}
	// An unattributed route failure has no model to match and is not cleared by session success.
	s.RecordHealth(ctx, "l4", "work", HealthResult{
		Agent: "claude", Kind: ErrKindModelRoute, Err: "model route failed", Source: HealthSourceCheck, At: now.Add(3 * time.Second),
	})
	s.recordSessionSuccessHealth(ctx, "l4", proto.Session{
		Launcher: "work", Agent: "claude", Model: "model-a", UpdatedAt: now.Add(4 * time.Second),
	})
	if got := healthState(s, "l4", "work"); got.Kind != ErrKindModelRoute {
		t.Fatalf("unattributed route failure was cleared by session success: %+v", got)
	}

	// Multi-protocol: only the matching endpoint's route failure may clear.
	const channel = "relay-mp"
	if err := s.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-claude", Agent: "claude", Channel: channel, BaseURL: "https://gw.example", Model: "model-a"}, Share: "all"},
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-codex", Agent: "codex", Channel: channel, BaseURL: "https://gw.example/v1", Model: "model-b"}, Share: "all"},
	}); err != nil {
		t.Fatal(err)
	}
	f.launcherList = append(f.launcherList,
		proto.Launcher{Name: "relay-claude", Source: "persona", Agent: "claude"},
		proto.Launcher{Name: "relay-codex", Source: "persona", Agent: "codex"},
	)
	mpNow := time.Now()
	s.RecordHealth(ctx, "l4", "relay-claude", HealthResult{
		Agent: "claude", Model: "model-a", Kind: ErrKindModelRoute,
		Err: "API Error: 400 Model route not found for caller", Source: HealthSourceCheck, At: mpNow.Add(-time.Minute),
	})
	s.recordSessionSuccessHealth(ctx, "l4", proto.Session{
		Launcher: "relay-claude", Agent: "claude", Model: "model-b", UpdatedAt: mpNow.Add(time.Second),
	})
	if got, _ := s.LauncherHealth(ctx, "l4", "relay-claude"); got.Kind != ErrKindModelRoute {
		t.Fatalf("sibling model on same endpoint cleared route failure: %+v", got)
	}
	s.recordSessionSuccessHealth(ctx, "l4", proto.Session{
		Launcher: "relay-claude", Agent: "claude", Model: "model-a", UpdatedAt: mpNow.Add(2 * time.Second),
	})
	if got, _ := s.LauncherHealth(ctx, "l4", "relay-claude"); got.Kind != "" || got.State == HealthFailing {
		t.Fatalf("matching endpoint session success did not clear route failure: %+v", got)
	}
}

func TestWithEndpointProjectsRouteModelPerEndpoint(t *testing.T) {
	now := time.Now()
	rec := LauncherHealth{
		Machine: "box", Launcher: "relay", Channel: "relay", ChannelKind: proto.ChannelManaged,
		State: HealthFailing, Kind: ErrKindModelRoute, Model: "model-a", RouteModel: "model-a",
		Endpoints: []assistantwire.EndpointHealth{
			{Protocol: proto.ProtocolAnthropicMessages, Launcher: "relay-claude", State: assistantwire.LauncherHealthFailing, Kind: assistantwire.LauncherErrorKind(ErrKindModelRoute), Model: "model-a", CheckedAt: now},
			{Protocol: proto.ProtocolOpenAIResponses, Launcher: "relay-codex", State: assistantwire.LauncherHealthFailing, Kind: assistantwire.LauncherErrorKind(ErrKindModelRoute), Model: "model-b", CheckedAt: now},
		},
	}
	if got := rec.withEndpoint(rec.Endpoints[0], ""); got.RouteModel != "model-a" {
		t.Fatalf("endpoint A route model = %q, want model-a", got.RouteModel)
	}
	if got := rec.withEndpoint(rec.Endpoints[1], ""); got.RouteModel != "model-b" {
		t.Fatalf("endpoint B route model = %q, want model-b", got.RouteModel)
	}

	// A non-route endpoint winning aggregation must not erase a route-failed sibling's attribution.
	rec2 := LauncherHealth{
		Machine: "box", Launcher: "relay", Channel: "relay", ChannelKind: proto.ChannelManaged,
		Endpoints: []assistantwire.EndpointHealth{
			{Protocol: proto.ProtocolAnthropicMessages, Launcher: "relay-claude", State: assistantwire.LauncherHealthFailing, Kind: assistantwire.LauncherErrorKind(ErrKindAuth), Error: "401 invalid api key", CheckedAt: now},
			{Protocol: proto.ProtocolOpenAIResponses, Launcher: "relay-codex", State: assistantwire.LauncherHealthFailing, Kind: assistantwire.LauncherErrorKind(ErrKindModelRoute), Error: "Unknown model ID: model-c", CheckedAt: now},
		},
	}
	aggregateEndpoints(&rec2, "relay")
	if rec2.Kind != ErrKindAuth || rec2.RouteModel != "" {
		t.Fatalf("non-route winner aggregate = kind %q route %q, want auth and empty", rec2.Kind, rec2.RouteModel)
	}
	if got := rec2.withEndpoint(rec2.Endpoints[0], ""); got.RouteModel != "" {
		t.Fatalf("non-route endpoint retained route model %q", got.RouteModel)
	}
	if got := rec2.withEndpoint(rec2.Endpoints[1], ""); got.RouteModel != "model-c" {
		t.Fatalf("route sibling endpoint lost route model: %q", got.RouteModel)
	}
}

func TestAggregateEndpointsRecoversRouteModelFromError(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	const channel = "relay-mp"
	if err := s.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-claude", Agent: "claude", Channel: channel, BaseURL: "https://gw.example", Model: "model-m"}, Share: "all"},
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-codex", Agent: "codex", Channel: channel, BaseURL: "https://gw.example/v1", Model: "model-s"}, Share: "all"},
	}); err != nil {
		t.Fatal(err)
	}
	f.launcherList = append(f.launcherList,
		proto.Launcher{Name: "relay-claude", Source: "persona", Agent: "claude"},
		proto.Launcher{Name: "relay-codex", Source: "persona", Agent: "codex"},
	)
	rec := s.RecordHealth(ctx, "l4", "relay-claude", HealthResult{
		Agent: "claude", Kind: ErrKindModelRoute, Err: "Unknown model ID: model-m",
		Source: HealthSourceCheck,
	})
	if rec.Kind != ErrKindModelRoute || rec.RouteModel != "model-m" || rec.RouteWide {
		t.Fatalf("aggregate route attribution = %+v, want model-m", rec)
	}
	if _, bad := s.LauncherUnusableFor(ctx, "l4", "relay-claude", "model-m"); !bad {
		t.Fatal("failed model M was not blocked")
	}
	if _, bad := s.LauncherUnusableFor(ctx, "l4", "relay-claude", "model-s"); bad {
		t.Fatal("healthy sibling S was blocked")
	}
}

func TestChatAndFallbackGatesBlockMatchingRouteModel(t *testing.T) {
	s, _ := launcherHealthHub(t)
	ctx := t.Context()
	s.RecordHealth(ctx, "l4", "work", HealthResult{
		Agent: "claude", Model: "model-m", Kind: ErrKindModelRoute,
		Err: "API Error: 400 Model route not found for caller", Source: HealthSourceCheck,
	})
	if got := s.chatBlockKey(ctx, "l4", "work", "model-m"); got != "assistant-feishu_cards.model_connection" {
		t.Fatalf("chatBlockKey for failed model = %q, want model_connection", got)
	}
	if got := s.chatBlockKey(ctx, "l4", "work", "model-s"); got != "" {
		t.Fatalf("chatBlockKey for healthy sibling = %q, want empty", got)
	}
	if _, bad := s.FallbackRestoreBlocked(ctx, "l4", "work", "model-m"); !bad {
		t.Fatal("FallbackRestoreBlocked admitted failed model M")
	}
	if _, bad := s.FallbackRestoreBlocked(ctx, "l4", "work", "model-s"); bad {
		t.Fatal("FallbackRestoreBlocked blocked healthy sibling S")
	}
}

func TestFallbackChainReferencesAdmitNativeAccount(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	f.launcherList = []proto.Launcher{
		{Name: "work"},
		{Name: "codex", Source: "zshrc", Agent: "codex"},
		{Name: "agy", Source: "antigravity", Agent: "agy"},
	}
	fallbacks := []assistantwire.PurposeFallbackBinding{{Provider: "launcher.codex"}}
	if err := s.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{
		Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.work"}, Fallbacks: &fallbacks,
	}); err != nil {
		t.Fatal(err)
	}
	refs, known := s.healthReferences(ctx)
	if !known || len(refs["codex"]) == 0 {
		t.Fatalf("fallback-only reference missing: known=%v refs=%v", known, refs)
	}
	codexTarget := s.ResolveHealthTarget(ctx, "l4", "codex")
	if !s.nativeAccountProbeAdmitted(ctx, "l4", "codex", codexTarget, proto.Launcher{Name: "codex"}) {
		t.Fatal("fallback-referenced native account was not admitted")
	}
	agyTarget := s.ResolveHealthTarget(ctx, "l4", "agy")
	if s.nativeAccountProbeAdmitted(ctx, "l4", "agy", agyTarget, proto.Launcher{Name: "agy"}) {
		t.Fatal("unreferenced native account was admitted")
	}

	// Automatic recovery with health on probes the fallback-referenced account only.
	var codexProbes atomic.Int32
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(machine string, raw json.RawMessage) (any, error) {
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &p)
		if machine == "l4" && p.Name == "codex" {
			codexProbes.Add(1)
		}
		return proto.LauncherCheck{OK: true, Agent: "codex", Model: "m"}, nil
	})
	old := time.Now().Add(-HealthQuotaRecheck - time.Hour)
	s.RecordHealth(ctx, "l4", "codex", HealthResult{Agent: "codex", Kind: ErrKindTimeout, Err: "timed out", Source: HealthSourceCheck, At: old})
	s.HealthRound(ctx, true)
	if codexProbes.Load() != 1 {
		t.Fatalf("fallback-referenced account automatic probes = %d, want 1", codexProbes.Load())
	}
	// With health off no automatic probe runs.
	f.hello.Agents.LauncherHealth.Enabled = new(false)
	codexProbes.Store(0)
	s.RecordHealth(ctx, "l4", "codex", HealthResult{Agent: "codex", Kind: ErrKindTimeout, Err: "timed out", Source: HealthSourceCheck, At: old})
	s.HealthRound(ctx, true)
	if codexProbes.Load() != 0 {
		t.Fatalf("health-off automatic probes = %d, want 0", codexProbes.Load())
	}
	// On-demand probe admitted only while health is on.
	s.RecordHealth(ctx, "l4", "codex", HealthResult{Agent: "codex", Kind: ErrKindAuth, Err: "API Error: 401 invalid api key", Source: HealthSourceCheck})
	_, _ = s.LauncherUnusableNow(ctx, "l4", "codex")
	if codexProbes.Load() != 0 {
		t.Fatalf("health-off on-demand probes = %d, want 0", codexProbes.Load())
	}
	f.hello.Agents.LauncherHealth.Enabled = new(true)
	_, _ = s.LauncherUnusableNow(ctx, "l4", "codex")
	if codexProbes.Load() != 1 {
		t.Fatalf("fallback-referenced on-demand probes = %d, want 1", codexProbes.Load())
	}
}

func TestPurposeFallbackSelectorScopesRouteFailure(t *testing.T) {
	r := newTriageRig(t)
	ctx := t.Context()
	machine := r.s.host.Settings(ctx).machineID
	primary, err := r.s.ResolveModel(ctx, "inbox.triage")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := r.s.ApiConfig(ctx, primary)
	if err != nil {
		t.Fatal(err)
	}
	r.s.RecordHealth(ctx, machine, "spare-conn", HealthResult{
		Agent: "claude", Model: "model-m", Kind: ErrKindModelRoute,
		Err: "Unknown model ID: model-m", Source: HealthSourceCheck,
	})
	setFallback := func(model string) {
		t.Helper()
		if err := r.s.PutSetting(ctx, PurposeFallbacksKey, map[string][]assistantwire.PurposeFallbackBinding{
			"inbox.triage": {{Provider: "launcher.spare-conn", Model: model}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	setFallback("model-m")
	if provider, _, _, _, ok := r.s.resolveHealthyPurposeFallback(ctx, "inbox.triage", primary, cfg, false); ok {
		t.Fatalf("failed route model selected fallback %q", provider)
	}
	setFallback("model-s")
	provider, _, _, _, ok := r.s.resolveHealthyPurposeFallback(ctx, "inbox.triage", primary, cfg, false)
	if !ok || provider != "launcher.spare-conn" {
		t.Fatalf("healthy sibling fallback = %q ok=%v, want launcher.spare-conn", provider, ok)
	}
}

func TestHealthReferencesIncludeStandaloneRolesAndLimitFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *Component)
	}{
		{
			name: "standalone model_tiers",
			setup: func(t *testing.T, s *Component) {
				t.Helper()
				if err := s.PutSetting(t.Context(), modelRolesKey, modelRoleSettings{
					Revision: 1,
					Tiers:    map[string]ModelTier{"dev": {Candidates: []TierCandidate{{Launcher: "codex"}}}},
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "assistant limit_fallbacks",
			setup: func(t *testing.T, s *Component) {
				t.Helper()
				if err := s.PutSetting(t.Context(), settings.ProfileKey, map[string]any{
					"limit_fallbacks": []string{"codex"},
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "supervision role fallbacks",
			setup: func(t *testing.T, s *Component) {
				t.Helper()
				if err := s.PutSetting(t.Context(), ModelRecordKey(PurposeSupervise), ModelRecord{
					Revision: 1,
					Role:     &supervisionRole{Fallbacks: []TierCandidate{{Launcher: "codex"}}},
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			ctx := t.Context()
			f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Source: "zshrc", Agent: "codex"})
			tc.setup(t, s)
			refs, known := s.healthReferences(ctx)
			if !known || len(refs["codex"]) == 0 {
				t.Fatalf("codex reference missing: known=%v refs=%v", known, refs)
			}
			target := s.ResolveHealthTarget(ctx, "l4", "codex")
			if !s.nativeAccountProbeAdmitted(ctx, "l4", "codex", target, proto.Launcher{Name: "codex"}) {
				t.Fatal("referenced native account was not admitted")
			}
		})
	}
}

func TestUnattributedRouteFailureSparesExplicitSiblingInFallbackGates(t *testing.T) {
	t.Run("purpose circuit direct API fallback", func(t *testing.T) {
		r := newTriageRig(t)
		ctx := t.Context()
		machine := r.s.host.Settings(ctx).machineID
		primary, err := r.s.ResolveModel(ctx, "inbox.triage")
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := r.s.ApiConfig(ctx, primary)
		if err != nil {
			t.Fatal(err)
		}
		r.s.RecordHealth(ctx, machine, "spare-conn", HealthResult{
			Agent: "claude", Kind: ErrKindModelRoute, Err: "model route failed", Source: HealthSourceCheck,
		})
		if err := r.s.PutSetting(ctx, PurposeFallbacksKey, map[string][]assistantwire.PurposeFallbackBinding{
			"inbox.triage": {{Provider: "launcher.spare-conn", Model: "model-s"}},
		}); err != nil {
			t.Fatal(err)
		}
		provider, _, _, _, ok := r.s.resolveHealthyPurposeFallback(ctx, "inbox.triage", primary, cfg, false)
		if !ok || provider != "launcher.spare-conn" {
			t.Fatalf("unattributed route failure rejected explicit sibling: %q ok=%v", provider, ok)
		}
	})

	t.Run("inbox backup ready", func(t *testing.T) {
		component, hub, _ := modelService(t)
		ctx := t.Context()
		hub.launcherList = []proto.Launcher{{Name: "work", Agent: "claude", Source: "zshrc", InboxPolicy: true}}
		setModel(t, component, "agent.new", assistantwire.ModelBinding{Provider: "launcher.work", Model: "model-s"})
		component.RecordHealth(ctx, "server", "work", HealthResult{
			Agent: "claude", Kind: ErrKindModelRoute, Err: "model route failed", Source: HealthSourceCheck,
		})
		if !component.inboxBackupReady(ctx, "server") {
			t.Fatal("unattributed route failure rejected explicit sibling in inbox backup readiness")
		}
	})
}

func TestGatewayRuntimeCandidateDoesNotAdmitNativeAccount(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Source: "zshrc", Agent: "codex"})
	target := s.ResolveHealthTarget(ctx, "l4", "codex")
	profiles := ModelProfiles{Revision: 1, Profiles: []ModelProfile{{
		ID: "p1", Name: "P1",
		Tiers: map[string]ModelTier{"dev": {Candidates: []TierCandidate{{Runtime: "codex", Channel: "team-gw"}}}},
	}}}
	if err := s.PutSetting(ctx, ModelProfilesKey, profiles); err != nil {
		t.Fatal(err)
	}
	refs, _ := s.healthReferences(ctx)
	if len(refs["codex"]) != 0 {
		t.Fatalf("gateway runtime candidate added native codex reference: %v", refs["codex"])
	}
	if s.nativeAccountProbeAdmitted(ctx, "l4", "codex", target, proto.Launcher{Name: "codex"}) {
		t.Fatal("gateway runtime candidate admitted native account")
	}
	profiles.Profiles[0].Tiers["dev"] = ModelTier{Candidates: []TierCandidate{{Launcher: "codex"}}}
	if err := s.PutSetting(ctx, ModelProfilesKey, profiles); err != nil {
		t.Fatal(err)
	}
	if !s.nativeAccountProbeAdmitted(ctx, "l4", "codex", target, proto.Launcher{Name: "codex"}) {
		t.Fatal("direct native launcher reference did not admit account")
	}
}

func TestSpecificOptInDenialOverridesBroadEnable(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Source: "zshrc", Agent: "codex"})
	target := s.ResolveHealthTarget(ctx, "l4", "codex")
	entry := func(machine string, enabled bool) discoveredOptInEntry {
		return discoveredOptInEntry{
			Key:     discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "codex"),
			Machine: machine, Source: "zshrc", Launcher: "codex", Enabled: enabled,
		}
	}
	if err := s.PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
		Version: discoveredOptInVersion, Initialized: true,
		Enabled: []discoveredOptInEntry{entry("*", true), entry("l4", false)},
	}); err != nil {
		t.Fatal(err)
	}
	if s.nativeAccountProbeAdmitted(ctx, "l4", "codex", target, proto.Launcher{Name: "codex"}) {
		t.Fatal("specific disabled opt-in was overridden by broad enable")
	}
	if !s.nativeAccountProbeAdmitted(ctx, "box", "codex", target, proto.Launcher{Name: "codex"}) {
		t.Fatal("broad enable did not admit other machine")
	}
}

func TestOrderedTierKeepsDeclaredOrderOverSameChannelPreference(t *testing.T) {
	s, _, _ := policyService(t)
	ctx := t.Context()
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{
		"ordered": {CandidatePolicy: CandidatePolicyOrdered, Candidates: []TierCandidate{
			{Launcher: "claude", Model: "m0"},
			{Launcher: "codex", Model: "m1"},
			{Launcher: "claude", Model: "m2"},
		}},
	}, nil)
	s.RecordHealth(ctx, "server", "claude", HealthResult{
		Agent: "claude", Model: "m0", Kind: ErrKindModelRoute,
		Err: "Unknown model ID: m0", Source: HealthSourceCheck,
	})
	pick, err := s.PickTierCandidate(ctx, "ordered", TierFacts{Machine: "server"})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 1 || pick.Checks[0].Available || !pick.Checks[1].Available || !pick.Checks[2].Available {
		t.Fatalf("ordered pick = candidate %d checks %+v, want earlier cross-channel candidate 1", pick.Candidate, pick.Checks)
	}
}
