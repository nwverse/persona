package collect

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devices/usagestore"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// memStore is the platform settings store the in-memory self-check fixtures embed.
type memStore = platformtest.MemStore

// fakeSettings is the SettingsFacts a test sets.
type fakeSettings struct {
	main, mainMachine, supervisor, supervisorMachine, machine, quietHours string
	notes                                                                 *string
	instructionMode                                                       string
}

func (s fakeSettings) Main() string                          { return s.main }
func (s fakeSettings) MainMachineID() string                 { return s.mainMachine }
func (s fakeSettings) BackgroundSupervisor() string          { return s.supervisor }
func (s fakeSettings) BackgroundSupervisorMachineID() string { return s.supervisorMachine }
func (s fakeSettings) MachineID() string                     { return s.machine }
func (s fakeSettings) QuietHours() string                    { return s.quietHours }
func (s fakeSettings) Location() *time.Location              { return time.UTC }
func (s fakeSettings) NotesValue() *string                   { return s.notes }
func (s fakeSettings) InstructionMode() string               { return s.instructionMode }

// fakeHost implements Host over a platformtest.FakeBase.
type fakeHost struct {
	*platformtest.FakeBase
	settings       fakeSettings
	lastGood       fakeSettings
	hubPresent     bool
	snapshots      []assistantwire.PurposeModelHealth
	modelUsage     map[string]db.ModelUsage
	modelUsageErr  error
	usageAvailable bool
	cards          map[string][]assistantwire.CardLedgerCount
	cardsOK        bool
	leaders        []string
	leaderNames    map[string]string
	inactive       []string
	directions     map[string]directionFact
	outbound       map[string][]assistantwire.InboxOutboundOption
	outboundErr    map[string]error
	devices        []devices.Summary
	shown          map[string]devices.Shown
	sessions       map[string][]proto.Session
	fleetNames     map[string]string
	canonical      func(string) string
	nodeCalls      int
	autopull       *assistantwire.SelfCheckAutopullStatus
	reviewTarget   assistantwire.AutoReviewTarget
	reviewConfig   assistantwire.ReviewConfig
	notes          string
}

type directionFact struct {
	direction directionowner.Direction
	exists    bool
	loaded    bool
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	return &fakeHost{
		FakeBase:    platformtest.NewBase(t),
		hubPresent:  true,
		settings:    fakeSettings{machine: "m1"},
		lastGood:    fakeSettings{machine: "m1"},
		cardsOK:     true,
		cards:       map[string][]assistantwire.CardLedgerCount{},
		shown:       map[string]devices.Shown{},
		sessions:    map[string][]proto.Session{},
		fleetNames:  map[string]string{},
		outbound:    map[string][]assistantwire.InboxOutboundOption{},
		outboundErr: map[string]error{},
		canonical:   func(id string) string { return id },
	}
}

// withMachine mirrors the root fixture's hub setup; the collector only checks HubPresent.
func (h *fakeHost) withMachine() *fakeHost { return h }

func (h *fakeHost) HubPresent() bool                       { return h.hubPresent }
func (h *fakeHost) Settings(context.Context) SettingsFacts { return h.settings }
func (h *fakeHost) SettingsLastGood(context.Context) SettingsFacts {
	return h.lastGood
}
func (h *fakeHost) NodeCall(context.Context, string, string, any, any) error {
	h.nodeCalls++
	return nil
}
func (h *fakeHost) FleetSummaries() ([]devices.Summary, bool) { return h.devices, h.devices != nil }
func (h *fakeHost) DeviceShown(id string) (bool, bool) {
	sh, ok := h.shown[id]
	return sh.Listed, ok
}
func (h *fakeHost) ListedSessions(_ context.Context, machine string) ([]proto.Session, error) {
	return h.sessions[machine], nil
}
func (h *fakeHost) CanonicalMachine(id string) string { return h.canonical(id) }
func (h *fakeHost) HasNode(string) bool               { return false }
func (h *fakeHost) FleetMachineName(id string) (string, bool) {
	name, ok := h.fleetNames[id]
	return name, ok
}
func (h *fakeHost) CardsOnChecked(_ context.Context, day string) ([]assistantwire.CardLedgerCount, bool) {
	return h.cards[day], h.cardsOK
}
func (h *fakeHost) PurposeHealthSnapshots() []assistantwire.PurposeModelHealth { return h.snapshots }
func (h *fakeHost) ModelUsageByPurpose(context.Context, time.Time, int) (map[string]db.ModelUsage, bool, error) {
	return h.modelUsage, h.usageAvailable, h.modelUsageErr
}
func (h *fakeHost) RuleAudit(context.Context, time.Time, time.Time) *assistantwire.RuleAuditSummary {
	return nil
}
func (h *fakeHost) CurrentLeaders(context.Context, SettingsFacts) ([]string, map[string]string) {
	return h.leaders, h.leaderNames
}
func (h *fakeHost) CurrentLeadersNamed(context.Context, SettingsFacts, map[string]string, bool) ([]string, map[string]string) {
	return h.leaders, h.leaderNames
}
func (h *fakeHost) InactiveDirectionLeaders(context.Context, []string) ([]string, error) {
	return h.inactive, nil
}
func (h *fakeHost) DirectionSnapshot(_ context.Context, id string) (directionowner.Direction, bool, bool) {
	f := h.directions[id]
	return f.direction, f.exists, f.loaded
}
func (h *fakeHost) DirectionMachine(context.Context, SettingsFacts, string) string { return "" }
func (h *fakeHost) EffectiveBoardMachine(string) string                            { return "m1" }
func (h *fakeHost) KnowledgeEngine(context.Context) (*kb.Engine, error)            { return nil, nil }
func (h *fakeHost) OutboundOptions(_ context.Context, _, target string) []assistantwire.InboxOutboundOption {
	if err := h.outboundErr[target]; err != nil {
		return nil
	}
	return h.outbound[target]
}
func (h *fakeHost) AutopullStatus(context.Context, time.Time) *assistantwire.SelfCheckAutopullStatus {
	return h.autopull
}
func (h *fakeHost) ReviewTarget(context.Context) assistantwire.AutoReviewTarget {
	return h.reviewTarget
}
func (h *fakeHost) ReviewConfig(context.Context) assistantwire.ReviewConfig { return h.reviewConfig }
func (h *fakeHost) AssistantNotes(context.Context) string                   { return h.notes }

// fakeTodos implements Todos.
type fakeTodos struct {
	loadErr    error
	loadCalls  int
	stalled    []StalledTodo
	reviews    []todobook.AutoReview
	efficiency []EfficiencyEntry
}

func (t *fakeTodos) Load(context.Context) error { t.loadCalls++; return t.loadErr }
func (t *fakeTodos) Stalled() []StalledTodo     { return t.stalled }
func (t *fakeTodos) ReviewsEndedIn(time.Time, time.Time) []todobook.AutoReview {
	return t.reviews
}
func (t *fakeTodos) EfficiencySamples(time.Time, time.Time) []EfficiencyEntry {
	return t.efficiency
}
func (t *fakeTodos) UnattendedCounts(context.Context) (int, int) { return 0, 0 }

// selfCheckTestStore implements the confirmation, north-star, model-usage and sent-as-user reads in memory.
type selfCheckTestStore struct {
	*memStore
	confirmCounts []db.ConfirmationCount
	confirmErr    error
	nsCards       []db.NorthStarCard
	nsErr         error
	modelUsage    map[string]db.ModelUsage
	sentAsUser    []connectorwire.SentAsUser
}

func (s *selfCheckTestStore) MarkConfirmationNotified(context.Context, string, time.Time, time.Time, string) error {
	return nil
}
func (s *selfCheckTestStore) MarkConfirmationAutoAuthorized(context.Context, string, time.Time, time.Time, string, string) error {
	return nil
}
func (s *selfCheckTestStore) ConfirmationCounts(context.Context, time.Time, time.Time) ([]db.ConfirmationCount, error) {
	if s.confirmErr != nil {
		return nil, s.confirmErr
	}
	return s.confirmCounts, nil
}
func (s *selfCheckTestStore) NorthStarCards(_ context.Context, since, until time.Time) ([]db.NorthStarCard, error) {
	if s.nsErr != nil {
		return nil, s.nsErr
	}
	var out []db.NorthStarCard
	in := func(t *time.Time) bool { return t != nil && !t.Before(since) && !t.After(until) }
	for _, c := range s.nsCards {
		if in(c.UserNotifiedAt) || in(c.AutoAuthorizedAt) {
			out = append(out, c)
		}
	}
	return out, nil
}
func (s *selfCheckTestStore) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return nil, nil
}
func (s *selfCheckTestStore) SentAsUsersForArchive(_ context.Context, connector string, since, until time.Time) ([]connectorwire.SentAsUser, error) {
	var out []connectorwire.SentAsUser
	for _, row := range s.sentAsUser {
		if (connector == "" || row.Connector == connector) && !row.At.Before(since) && row.At.Before(until) {
			out = append(out, row)
		}
	}
	return out, nil
}

// selfCheckConfirmOnlyStore implements confirmationStore only.
type selfCheckConfirmOnlyStore struct {
	*memStore
	confirmCounts []db.ConfirmationCount
}

func (s *selfCheckConfirmOnlyStore) MarkConfirmationNotified(context.Context, string, time.Time, time.Time, string) error {
	return nil
}
func (s *selfCheckConfirmOnlyStore) MarkConfirmationAutoAuthorized(context.Context, string, time.Time, time.Time, string, string) error {
	return nil
}
func (s *selfCheckConfirmOnlyStore) ConfirmationCounts(context.Context, time.Time, time.Time) ([]db.ConfirmationCount, error) {
	return s.confirmCounts, nil
}

// throughputUsageSample is one raw model-usage row for the in-memory span aggregation.
type throughputUsageSample struct {
	At         time.Time
	Machine    string
	Agent      string
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
	Requests   int
}

// selfCheckThroughputTestStore adds usage-span and work-event reads.
type selfCheckThroughputTestStore struct {
	*selfCheckTestStore
	usageRows       []throughputUsageSample
	usageMachineErr error
	usageAgentErr   error
	workEvents      []db.WorkEvent
	workEventsErr   error

	usageCalls      atomic.Int32
	workEventCalls  atomic.Int32
	northStarCalls  atomic.Int32
	lastUsageBounds []time.Time
}

func (s *selfCheckThroughputTestStore) NorthStarCards(ctx context.Context, since, until time.Time) ([]db.NorthStarCard, error) {
	s.northStarCalls.Add(1)
	return s.selfCheckTestStore.NorthStarCards(ctx, since, until)
}

func (s *selfCheckThroughputTestStore) UsageSpans(_ context.Context, bounds []time.Time, by usagestore.UsageBy) ([]usagestore.UsageSpan, error) {
	s.usageCalls.Add(1)
	if by == usagestore.UsageByMachine {
		s.lastUsageBounds = slices.Clone(bounds)
		if s.usageMachineErr != nil {
			return nil, s.usageMachineErr
		}
	}
	if by == usagestore.UsageByAgent && s.usageAgentErr != nil {
		return nil, s.usageAgentErr
	}
	if len(bounds) < 2 {
		return nil, nil
	}
	type key struct {
		span    int
		machine string
		agent   string
	}
	agg := map[key]*usagestore.UsageSpan{}
	start, end := bounds[0], bounds[len(bounds)-1]
	for _, r := range s.usageRows {
		if r.At.Before(start) || !r.At.Before(end) {
			continue
		}
		idx := sort.Search(len(bounds), func(i int) bool { return bounds[i].After(r.At) }) - 1
		if idx < 0 || idx >= len(bounds)-1 {
			continue
		}
		k := key{span: idx}
		switch by {
		case usagestore.UsageByMachine:
			k.machine = r.Machine
		case usagestore.UsageByAgent:
			k.agent = r.Agent
		}
		sp := agg[k]
		if sp == nil {
			sp = &usagestore.UsageSpan{Span: idx, Machine: wireids.MachineID(k.machine), Agent: k.agent}
			agg[k] = sp
		}
		sp.Input += r.Input
		sp.CacheWrite += r.CacheWrite
		sp.CacheRead += r.CacheRead
		sp.Output += r.Output
		sp.Requests += r.Requests
	}
	out := make([]usagestore.UsageSpan, 0, len(agg))
	for _, sp := range agg {
		out = append(out, *sp)
	}
	slices.SortFunc(out, func(a, b usagestore.UsageSpan) int {
		if a.Span != b.Span {
			return a.Span - b.Span
		}
		if a.Machine != b.Machine {
			if a.Machine < b.Machine {
				return -1
			}
			return 1
		}
		if a.Agent < b.Agent {
			return -1
		}
		if a.Agent > b.Agent {
			return 1
		}
		return 0
	})
	return out, nil
}

func (s *selfCheckThroughputTestStore) WorkEventsBetween(_ context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error) {
	s.workEventCalls.Add(1)
	if s.workEventsErr != nil {
		return nil, s.workEventsErr
	}
	out := []db.WorkEvent{}
	for _, e := range s.workEvents {
		if e.At.Before(since) || e.At.After(until) {
			continue
		}
		if len(kinds) > 0 && !slices.Contains(kinds, e.Kind) {
			continue
		}
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) })
	return out, nil
}

// testService is the root Service stand-in: the migrated tests only reach the collector through it.
type testService struct {
	host *fakeHost
	c    *Component
}

func (s *testService) selfCheck() *Component { return s.c }

func newServiceOn(t testing.TB, h *fakeHost, st any) *testService {
	t.Helper()
	h.SetStore(st.(platform.Store))
	switch base := st.(type) {
	case *selfCheckTestStore:
		h.modelUsage = base.modelUsage
		h.usageAvailable = true
	case *selfCheckThroughputTestStore:
		h.modelUsage = base.modelUsage
		h.usageAvailable = true
	}
	todos := &fakeTodos{}
	return &testService{host: h, c: New(h, h, h, h, todos)}
}

func answerOutboundPrepare(h *fakeHost, scopes map[string]assistantwire.InboxOutboundOption, errTargets map[string]error) {
	for target, opt := range scopes {
		opt.OptionKey = "bot"
		opt.Key = proto.SenderKey(opt.Connector + ":bot")
		h.outbound[target] = []assistantwire.InboxOutboundOption{opt}
	}
	for target, err := range errTargets {
		h.outboundErr[target] = err
	}
}

func makeSentRow(at time.Time, connector, action, chat, identity, throughKind, scenario, outcome string) connectorwire.SentAsUser {
	target, _ := json.Marshal(map[string]string{"chat": chat, "identity": identity})
	through, _ := json.Marshal(map[string]string{"kind": throughKind, "scenario": scenario, "outcome": outcome})
	return connectorwire.SentAsUser{At: at, Connector: connector, Action: action, Target: target, LetThrough: through}
}

func approxEqual(a, b, eps float64) bool { return math.Abs(a-b) <= eps }
