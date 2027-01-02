package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// queuedPinCase is one message that waits in the queue of "chat", a direction lead switched to its second segment.
type queuedPinCase struct {
	Relayed bool   // queued under models.WithRelayedSend
	Named   string // what models.NamedModelParam says: "true", "false", or "" when the message does not say
	Engine  string // the segment's
	Deleted bool   // the segment's launcher was deleted
	Model   string // the segment's own model
	First   string // what the segment still waits for before its first turn: "" nothing, "switch", or a "handoff" alone
	Pin     string // "", "runs", "other engine", "unlisted", "external", or "refused": its launcher would do, its model would not
}

const pinnedModel, pinnedEffort = "model-pinned", "low"

// pinTakes is the rule in the docs' words (docs/assistant/model-config.md, #52969), not the code's: whether the message goes to the pin.
func (tc queuedPinCase) pinTakes() bool {
	switch {
	case tc.Pin != "runs", tc.Model != "": // no pin that can go on with the segment
		return false
	case tc.Engine == "codex" && tc.First != "": // the thread lives only in the process that the switch prepared
		return false
	case tc.Named == "true": // it keeps to the launcher or the model that it named
		return false
	case tc.Relayed: // where a direct relay goes
		return tc.Deleted
	}
	return tc.Named == "false" // typed; without the mark nobody knows where it is from
}

func (tc queuedPinCase) segmentLauncher() string {
	if tc.Deleted {
		return "gone"
	}
	return tc.Engine
}

// checkQueuedPin drains tc's message and checks where it went. A message that the pin does not take goes exactly where it
// would if there were no pin.
func checkQueuedPin(t *testing.T, fail func(string, ...any), tc queuedPinCase) {
	t.Helper()
	got := tc.drain(t, fail)
	if tc.pinTakes() {
		if want := tc.Engine + "-pinned"; got["launcher"] != want || got["model"] != pinnedModel || got["effort"] != pinnedEffort {
			fail("%+v: it runs on %v, %v, %v; want the pin: %s, %s, %s", tc, got["launcher"], got["model"], got["effort"], want, pinnedModel, pinnedEffort)
		}
		return
	}
	if !tc.Deleted && (got["launcher"] != tc.Engine || got["model"] != tc.Model) {
		fail("%+v: it runs on %v with model %v, want the segment's %s with %q", tc, got["launcher"], got["model"], tc.Engine, tc.Model)
	}
	unpinned := tc
	unpinned.Pin = ""
	want := unpinned.drain(t, fail)
	for _, key := range []string{"launcher", "model", "effort", "permission_mode"} {
		if got[key] != want[key] {
			fail("%+v: a pin that does not take it changes its %s: %v, without the pin %v", tc, key, got[key], want[key])
		}
	}
}

// TestRapidQueuedPinRouting draws every fact that decides whether a queued message goes to the direction pin (#52969). A pin
// that runs and a segment without a model come up more often: only there do the other facts decide.
func TestRapidQueuedPinRouting(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		checkQueuedPin(t, rt.Fatalf, queuedPinCase{
			Relayed: rapid.Bool().Draw(rt, "relayed"),
			Named:   rapid.SampledFrom([]string{"false", "true", ""}).Draw(rt, "named"),
			Engine:  rapid.SampledFrom([]string{"claude", "codex"}).Draw(rt, "engine"),
			Deleted: rapid.Bool().Draw(rt, "deleted"),
			Model:   rapid.SampledFrom([]string{"", "", "", "model-own"}).Draw(rt, "model"),
			First:   rapid.SampledFrom([]string{"", "switch", "handoff"}).Draw(rt, "first"),
			Pin:     rapid.SampledFrom([]string{"runs", "runs", "runs", "runs", "runs", "", "other engine", "unlisted", "external", "refused"}).Draw(rt, "pin"),
		})
	})
}

// TestQueuedPinRoutingMinimalFailures keeps what TestRapidQueuedPinRouting shrank to with one condition of the routing broken
// at a time; the first is the bug itself (#52969).
func TestQueuedPinRoutingMinimalFailures(t *testing.T) {
	for broken, tc := range map[string]struct {
		queuedPinCase
		want string
	}{
		"the queue never asks for the pin":                  {queuedPinCase{Named: "false", Engine: "claude", Pin: "runs"}, "claude-pinned"},
		"a named launcher or model is lost":                 {queuedPinCase{Named: "true", Engine: "claude", Pin: "runs"}, "claude"},
		"an unknown origin counts as typed":                 {queuedPinCase{Engine: "claude", Pin: "runs"}, "claude"},
		"a relay counts as typed":                           {queuedPinCase{Relayed: true, Named: "false", Engine: "claude", Pin: "runs"}, "claude"},
		"a relay stays on a deleted launcher":               {queuedPinCase{Relayed: true, Named: "false", Engine: "claude", Deleted: true, Pin: "runs"}, "claude-pinned"},
		"a Codex thread moves before its first turn":        {queuedPinCase{Named: "false", Engine: "codex", First: "switch", Pin: "runs"}, "codex"},
		"it moves once the switch is over, still unwritten": {queuedPinCase{Named: "false", Engine: "codex", First: "handoff", Pin: "runs"}, "codex"},
		"a Claude segment is held to the same":              {queuedPinCase{Named: "false", Engine: "claude", First: "switch", Pin: "runs"}, "claude-pinned"},
	} {
		t.Run(broken, func(t *testing.T) {
			checkQueuedPin(t, t.Fatalf, tc.queuedPinCase)
			if got := tc.drain(t, t.Fatalf)["launcher"]; got != tc.want {
				t.Fatalf("it runs on %v, want %s", got, tc.want)
			}
		})
	}
}

// drain runs DrainLogicalInput on tc's message and returns what the computer was sent.
func (tc queuedPinCase) drain(t *testing.T, fail func(string, ...any)) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	base := &platformtest.FakeBase{}
	params := map[string]any{"text": "waited", "client_msg_id": "waited"}
	if tc.Named != "" {
		params[models.NamedModelParam] = tc.Named == "true"
	}
	payload, _ := json.Marshal(queuedSwitchInput{Method: assistantwire.DeviceAssistantSend, Params: params, Relayed: tc.Relayed})
	conv := &db.LogicalConversation{MachineID: "server", SessionID: "chat", Epoch: 2, Segments: []logwire.Segment{
		{ID: "first", Ordinal: 1, MachineID: "server", SessionID: "chat", Launcher: "claude", Engine: "claude", State: "retired"},
		{ID: "second", Ordinal: 2, MachineID: "server", SessionID: "active", Launcher: tc.segmentLauncher(), Engine: tc.Engine, Model: tc.Model, Effort: "high", PermissionMode: "plan", State: "active"}}}
	if tc.First == "switch" {
		conv.Switch = &db.ConversationSwitch{OperationID: "change", ExpectedEpoch: 1, SourceSegment: "first", TargetSegment: "second", Phase: "active", Request: json.RawMessage(`{}`)}
	}
	st := &queuedPinStore{MemStore: &platformtest.MemStore{}, conv: conv, first: tc.First != "", input: &db.ConversationInput{ClientMsgID: "waited", Payload: payload}}
	pins := map[string]assistantwire.ModelDirectionPin{}
	if tc.Pin != "" {
		pinned := map[string]string{"runs": tc.Engine + "-pinned", "refused": tc.Engine + "-pinned", "unlisted": "not-there", "external": proto.ExternalLauncherName("example", "agent"),
			"other engine": map[string]string{"claude": "codex", "codex": "claude"}[tc.Engine] + "-pinned"}[tc.Pin]
		model := pinnedModel
		if tc.Pin == "refused" {
			model = "not a model"
		}
		pins["chat"] = assistantwire.ModelDirectionPin{DirectionID: "chat", Provider: models.LauncherProvider(pinned), Model: model, Effort: pinnedEffort}
	}
	optIn := []proto.DiscoveredOptInEntry{}
	for _, name := range []string{"claude-pinned", "codex-pinned"} {
		optIn = append(optIn, proto.DiscoveredOptInEntry{Machine: "server", Source: "zshrc", Launcher: name, Enabled: true})
	}
	for key, v := range map[string]any{
		"launchers.removed":                []map[string]any{{"name": "gone", "at": time.Now()}},
		models.DiscoveredOptInKey:          map[string]any{"version": 1, "initialized": true, "enabled": optIn},
		models.LaunchersManagedKey:         []models.StoredLauncher{},
		models.ModelRecordKey("assistant"): models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.claude"}},
		models.DirectionPinsKey:            pins,
	} {
		if err := st.PutSetting(ctx, key, v); err != nil {
			fail("%v", err)
		}
	}
	base.SetStore(st)
	base.SetDevices(assistantwire.Device{ID: "server"})
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != assistantwire.DeviceLaunchersList {
			return nil, errors.New("not faked: " + method)
		}
		return map[string]any{"launchers": queuedPinLaunchers}, nil
	})
	m := models.New(queuedPinModelsHost{FakeBase: base}, models.WithDirections(queuedPinLead{}))
	f := &queuedPinPorts{models: m}
	c := New(fakeHost{base}, WithDeviceServices(queuedPinDevices{queuedPinPorts: f}), WithDeliveryServices(queuedPinDelivery{}), WithHistoryFeedServices(queuedPinFeed{}),
		WithModelServices(queuedPinModels{queuedPinPorts: f}), WithSupervisionServices(queuedPinSupervision{}), WithSpaceDirectionServices(queuedPinSpaces{}),
		WithScheduleServices(queuedPinSchedule{}), WithSwitchPlatformServices(queuedPinPlatform{}))
	if err := c.DrainLogicalInput(ctx, st, conv); err != nil {
		fail("%+v: %v", tc, err)
	}
	if len(f.sent) != 1 || st.outcome != "accepted" {
		fail("%+v: sent %d times, settled as %q; want it once, accepted", tc, len(f.sent), st.outcome)
	}
	sent := f.sent[0]
	if sent["session_id"] != "active" || sent[models.NamedModelParam] != nil || sent["relayed"] != nil {
		fail("%+v: sent %v, want it in the active segment without the manager's marks", tc, sent)
	}
	return sent
}

// The fakes answer what the drain of one message asks. Each embeds its port, nil: anything else that is asked fails the test.

type queuedPinStore struct {
	*platformtest.MemStore
	LogicalSwitchStore
	LogicalDeliveryStore
	conv    *db.LogicalConversation
	first   bool // the segment's handoff is still to go with its first message
	input   *db.ConversationInput
	outcome string
}

// LogicalConversation has nothing to tell the apps once the message is settled.
func (*queuedPinStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

func (s *queuedPinStore) ConversationUnresolvedInput(context.Context, string, string) (*db.ConversationInput, error) {
	return nil, nil
}

func (s *queuedPinStore) ConversationInputPending(context.Context, string, string) (bool, error) {
	return true, nil
}

func (s *queuedPinStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return s.input, nil
}

func (s *queuedPinStore) ConversationPreparation(context.Context, string, string, string) (json.RawMessage, bool, error) {
	return json.RawMessage(`{}`), true, nil
}

func (s *queuedPinStore) ConversationPendingHandoff(context.Context, string, string, string) (json.RawMessage, error) {
	if !s.first {
		return nil, nil
	}
	return json.RawMessage(`{}`), nil
}

func (s *queuedPinStore) AcquireConversationLease(_ context.Context, r db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return &db.ConversationLease{Epoch: r.Epoch, ExpiresAt: time.Now().Add(r.TTL)}, s.conv, nil
}

func (s *queuedPinStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}

func (s *queuedPinStore) ConversationInputClaimCurrent(context.Context, string, string, int64, db.ConversationInput) (bool, error) {
	return true, nil
}

func (s *queuedPinStore) ConversationSegmentDispatched(context.Context, string, string, string) (bool, error) {
	return !s.first, nil
}

func (s *queuedPinStore) MarkConversationSegmentDispatched(context.Context, string, string, string) error {
	return nil
}

func (s *queuedPinStore) ResolveClaimedConversationDelivery(_ context.Context, _, _ string, _ int64, _ db.ConversationInput, _, outcome string) error {
	s.outcome = outcome
	return nil
}

type queuedPinPorts struct {
	models *models.Component
	sent   []map[string]any
}

type queuedPinDevices struct {
	DeviceServices
	*queuedPinPorts
}

func (queuedPinDevices) Epoch() string { return "test" }

func (d queuedPinDevices) PhysicalCall(_ context.Context, _ PhysicalBasis, _ int64, _ *HeldLease, _, method string, params any) (json.RawMessage, error) {
	if method == assistantwire.DeviceAssistantSend {
		d.sent = append(d.sent, params.(map[string]any))
	}
	return json.RawMessage(`{}`), nil
}

type queuedPinDelivery struct{ DeliveryServices }

func (queuedPinDelivery) ApplyQueuedRoutedWake(ctx context.Context, _ string, _ map[string]any) (context.Context, error) {
	return ctx, nil
}
func (queuedPinDelivery) CheckRoutedWake(context.Context, string) error { return nil }
func (queuedPinDelivery) PutSupervisionInstructions(context.Context, string, string, map[string]any) error {
	return nil
}

type queuedPinFeed struct{ HistoryFeedServices }

func (queuedPinFeed) PublishSoon() {}
func (queuedPinFeed) HistoryWake() {}

type queuedPinModels struct {
	ModelServices
	*queuedPinPorts
}

func (m queuedPinModels) Models() *models.Component { return m.models }
func (queuedPinModels) FollowsDefault(context.Context, string, string) (bool, string) {
	return true, models.PurposeMain
}

func (queuedPinModels) ConversationModelSource(context.Context, string, string) modelhttp.Source {
	return modelhttp.Source{}
}
func (queuedPinModels) FingerprintSegmentTurn(context.Context, map[string]any) error { return nil }
func (queuedPinModels) SegmentEngine(context.Context, string) func(string) (string, error) {
	return func(launcher string) (string, error) {
		for _, l := range queuedPinLaunchers {
			if l.Name == launcher {
				return l.Agent, nil
			}
		}
		return "", errors.New("the computer has no such launcher")
	}
}

type queuedPinSupervision struct{ SupervisionServices }

func (queuedPinSupervision) SupervisionRoleOf(context.Context, string) supervisionrole.Role {
	return supervisionrole.RoleLeader()
}
func (queuedPinSupervision) IsBackground(context.Context, string) bool { return false }

type queuedPinSpaces struct{ SpaceDirectionServices }

func (queuedPinSpaces) Directions() DirectionNotes                                             { return queuedPinNotes{} }
func (queuedPinSpaces) PutSessionProcess(context.Context, bool, map[string]any)                {}
func (queuedPinSpaces) CompactRole(context.Context, string, string) string                     { return "" }
func (queuedPinSpaces) PutCompactWindow(context.Context, string, string, map[string]any, bool) {}
func (queuedPinSpaces) PutCacheKeepalive(context.Context, string, string, bool, map[string]any) {
}

type queuedPinNotes struct{}

func (queuedPinNotes) SettleNotes(context.Context, *directionowner.NotesCarry, bool) {}

type queuedPinSchedule struct{ ScheduleServices }

func (queuedPinSchedule) Schedule() ScheduleFollowup { return queuedPinFollowup{} }

type queuedPinFollowup struct{}

func (queuedPinFollowup) KeepsFollowupModel(context.Context, string, string, map[string]any) bool {
	return false
}

type queuedPinPlatform struct{ SwitchPlatformServices }

func (queuedPinPlatform) Settings(context.Context) devicewire.SwitchSettings {
	return devicewire.SwitchSettings{}
}

func (queuedPinPlatform) StandalonePermissionStaleError() error {
	return errors.New("the card was answered")
}

// queuedPinLead has chat lead its direction.
type queuedPinLead struct{ models.DirectionPort }

func (queuedPinLead) IsDirectionLead(_ context.Context, sid string) bool { return sid == "chat" }

// DirectionIdentities: no direction changed hands.
func (queuedPinLead) DirectionIdentities(context.Context) (supervisionstore.Identities, error) {
	return supervisionstore.Identities{}, nil
}

// queuedPinLaunchers are what the computer lists.
var queuedPinLaunchers = []proto.Launcher{
	{Name: "claude", Source: "builtin", Agent: "claude", Assistant: true}, {Name: "codex", Source: "builtin", Agent: "codex", Assistant: true},
	{Name: "claude-pinned", Source: "zshrc", Agent: "claude", Assistant: true}, {Name: "codex-pinned", Source: "zshrc", Agent: "codex", Assistant: true},
}

// restOfModelsHost is the rest of models.Host, nil, one level down: what FakeBase answers comes first.
type restOfModelsHost struct{ models.Host }

type queuedPinModelsHost struct {
	*platformtest.FakeBase
	restOfModelsHost
}

func (queuedPinModelsHost) Settings(context.Context) models.SettingsView {
	return models.NewSettingsView("server", "main-chat", "server", "", "", nil, false)
}
func (queuedPinModelsHost) MachinePending(context.Context, string) bool { return false }
func (queuedPinModelsHost) DeviceLayer() models.DeviceLayer             { return nil }
func (queuedPinModelsHost) PhysicalDeviceLayer() models.DeviceLayer     { return nil }
func (queuedPinModelsHost) LogicalIndex(bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	return nil, nil, nil
}

func (queuedPinModelsHost) AdmissionLauncherGroups(context.Context) ([]models.LauncherGroup, bool) {
	return nil, true
}
