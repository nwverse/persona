package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// relayStateKey is the setting the relay ledger is saved in.
const relayStateKey = "assistant.relay"

// savedRelay is the relay ledger as it is stored, by its JSON names. The package that owns it hands out no such value.
type savedRelay struct {
	DeploymentFailures  map[string]time.Time             `json:"deployment_failures,omitempty"`
	CardWakes           map[string]relay.CardWake        `json:"card_wakes,omitempty"`
	Queue               map[string][]relay.Message       `json:"queue,omitempty"`
	Hops                map[string]savedHop              `json:"hops,omitempty"`
	SupervisePending    map[string]supervisequeue.Signal `json:"supervise_pending,omitempty"`
	LegacyBackground    map[string]bool                  `json:"legacy_background,omitempty"`
	Spawned             map[string]savedSpawn            `json:"spawned,omitempty"`
	Spoke               map[string]time.Time             `json:"spoke,omitempty"`
	Later               map[string][]relay.Message       `json:"later,omitempty"`
	LaterSends          map[string]relay.Carry           `json:"later_sends,omitempty"`
	Handed              map[string]time.Time             `json:"handed,omitempty"`
	Fanout              map[string]map[string]time.Time  `json:"fanout,omitempty"`
	KeptNotes           []keptwatch.Note                 `json:"kept_notes,omitempty"`
	SetupNotified       map[string][]string              `json:"setup_notified,omitempty"`
	ConsumedConclusions map[string]time.Time             `json:"consumed_conclusions,omitempty"`
}

type savedHop struct {
	Hop            int       `json:"hop"`
	At             time.Time `json:"at"`
	LastDeliveryID string    `json:"last_delivery_id,omitempty"`
	From           string    `json:"from,omitempty"`
}

type savedSpawn struct {
	Parent     string    `json:"parent"`
	PinMachine string    `json:"pin_machine,omitempty"`
	At         time.Time `json:"at"`
	Reported   bool      `json:"reported,omitempty"`
	Noticed    bool      `json:"noticed,omitempty"`
}

// savedRelayOf reads what a store was given for relayStateKey.
func savedRelayOf(v any) (st savedRelay) {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		panic(err)
	}
	return st
}

// What a sender may do, and how much is kept for a receiver, as the tests expect it.
const (
	relayPairMax          = 20
	relayFromMax          = 30
	relayNewMax           = 3
	relayNewMainMax       = 10
	relayQueueMax         = 5
	relayLaterMax         = 20
	relayLaterExternalMax = 10
	ownerLaterKeep        = 24 * time.Hour
)

// admitRelay is ReserveSend with the hop limit s is set to.
func admitRelay(s *Service, r relay.Route, from, to string, now time.Time) (relay.Admission, error) {
	here := s.settings(context.Background())
	r.MaxHops = autonomy.EffectiveRelayMaxHops(here.Permissions.SavedPolicy(), here.RelayMaxHops)
	return s.relays.ReserveSend(r, from, to, now)
}

func allowRelay(s *Service, r relay.Route, from, to string, now time.Time) (hop int, answer bool, err error) {
	a, err := admitRelay(s, r, from, to, now)
	return a.Hop, a.Answer, err
}

// openRound is a round's look at conversation id, which is idle and open.
type openRound struct{}

func (openRound) InTurnBusy(string) bool    { return false }
func (openRound) PendingSwitch(string) bool { return false }
func (openRound) WakeSwitch()               {}

// markSending has a round pick a message for conversation id, whose send does not end before unmarkSending. With nothing
// waiting there it is one of the test's own.
func markSending(t testing.TB, s *Service, id string) {
	t.Helper()
	if s.relays.QueueCount(id) == 0 {
		editRelay(t, s, func(st *savedRelay) {
			st.Queue[id] = []relay.Message{{From: "test", Tool: relay.NoticeTool, Text: "on its way", At: time.Now().UTC()}}
		})
	}
	c := proto.Session{SessionID: id, Status: proto.StatusIdle}
	s.relays.Round(context.Background(), []proto.Session{c}, []relay.ListedSession{{Session: c}}, openRound{})
	if !drainingNow(s, id) {
		t.Fatalf("no message for %s went on its way", id)
	}
	t.Cleanup(func() {
		if drainingNow(s, id) {
			unmarkSending(s, id)
		}
	})
}

// unmarkSending ends that send with nothing said of it.
func unmarkSending(s *Service, id string) {
	s.relays.GiveUpPicked("", id)
	s.relays.EndPicked()
	s.relays.StopHolds()
}

// relayMemory is what the ledger only remembers, as it gives it to the next hub.
type relayMemory struct {
	db.DeliveryTries
	Sent, A2A         map[string][]time.Time
	Woke, Quoted, Rnd map[string]time.Time
	Owner             map[string]savedOwnerTurn
	Announced         []string
}

type savedOwnerTurn struct {
	Msg                      string
	At                       time.Time
	Working, SinceInput, Agy bool
}

func relayMemoryOf(s *Service) (m relayMemory) {
	_, raw, err := s.relays.ExportMemory()
	if err == nil {
		err = json.Unmarshal(raw, &m)
	}
	if err != nil {
		panic(err)
	}
	return m
}

// editRelayMemory has s remember what change makes of that, in a ledger of its own.
func editRelayMemory(t testing.TB, s *Service, change func(m *relayMemory)) {
	t.Helper()
	m := relayMemoryOf(s)
	writerlease.EnsureMap(&m.Failed)
	writerlease.EnsureMap(&m.MsgFail)
	writerlease.EnsureMap(&m.Owner)
	change(&m)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	editRelayWith(t, s, func(*savedRelay) {}, raw)
}

// relayLimits are the limits of the owner's presence a test may change, by service (withSettings).
var relayLimits sync.Map // *Service -> *atomic.Pointer[relay.Timing]

// testRelayLedger is a ledger for s with the clock of the one before it and those limits.
func testRelayLedger(s *Service, hosts relay.Hosts) *relay.Ledger {
	limits, _ := relayLimits.Load(s)
	own, _ := limits.(*atomic.Pointer[relay.Timing])
	return relay.New(hosts, &s.sendFanout.Woken, s.relays.Now, own)
}

// keepPending has each of signals still to be said by s, exactly as it is given.
func keepPending(s *Service, signals ...supervisequeue.Signal) {
	v, _ := s.relays.ReadSignals(context.Background())
	for _, g := range signals {
		if cur, waits := v.Pending[g.ID()]; waits {
			s.relays.ReplaceSignal(context.Background(), cur, g)
		} else {
			s.relays.QueueSignal(context.Background(), g, nil, nil, nil, "")
		}
	}
}

// competingRelay changes the stored relay state as another hub that writes meanwhile does.
func competingRelay(st *casTestStore, change func(rs *savedRelay)) {
	var fresh savedRelay
	rev, _, err := st.SettingWithRevision(context.Background(), relayStateKey, &fresh)
	if err == nil {
		change(&fresh)
		_, _, err = st.compareSettingRevisionWithLease(nil, relayStateKey, rev, fresh)
	}
	if err != nil {
		panic(err)
	}
}

// rereadRelay has s read the relay state again before it uses it, with what it remembers as it is.
func rereadRelay(s *Service) {
	version, raw, err := s.relays.ExportMemory()
	if err != nil {
		panic(err)
	}
	s.relays.StopHolds()
	s.relays = testRelayLedger(s, relayHosts(s))
	if err := s.relays.ImportMemory(version, raw); err != nil {
		panic(err)
	}
}

// relayNow is what s has: the queues and signals as the ledger has them in memory, and the rest as it is stored. A service
// without a store has all of it in memory alone, where an answer's transaction shows it.
func relayNow(t testing.TB, s *Service) (st savedRelay) {
	t.Helper()
	v, ok := s.relays.ReadSignals(context.Background())
	if store := s.store(); store != nil {
		if _, err := store.Setting(context.Background(), relayStateKey, &st); err != nil && ok {
			t.Fatalf("read the stored relay state: %v", err)
		}
	} else if ok {
		look := &relayLook{}
		if err := s.relays.CommitExpiredAnswer(context.Background(), context.Background(), look, look, "nobody", relay.Message{}, nil, time.Now()); !errors.Is(err, errLooked) {
			t.Fatalf("read the relay state: %v", err)
		}
		st = savedRelayOf(look.state)
	}
	if ok {
		st.Queue, st.SupervisePending = v.Queues, v.Pending
	}
	return st
}

// relayLook is an answer's transaction that sees the state it is to be saved with and does not go through.
type relayLook struct{ state any }

var errLooked = errors.New("only looked")

func (*relayLook) Records() (key string, value any)                  { return "looked", nil }
func (*relayLook) Uncertain(error)                                   {}
func (*relayLook) Committed(*db.TodoRow, []db.TodoDecisionRow) error { return errLooked }
func (l *relayLook) CommitTodoAnswer(_ context.Context, _ string, _ []db.TodoDecisionRow, settings map[string]any, _ time.Time) (*db.TodoRow, []db.TodoDecisionRow, error) {
	l.state = settings[relayStateKey]
	return nil, nil, nil
}

// editRelay has s find the relay state as change leaves it, as after a restart: a ledger of its own reads it. What the one
// before only remembered goes to it as to the next hub.
func editRelay(t testing.TB, s *Service, change func(st *savedRelay)) {
	t.Helper()
	_, memory, err := s.relays.ExportMemory()
	if err != nil {
		t.Fatal(err)
	}
	editRelayWith(t, s, change, memory)
}

func editRelayWith(t testing.TB, s *Service, change func(st *savedRelay), memory []byte) {
	t.Helper()
	st := relayNow(t, s)
	writerlease.EnsureMap(&st.DeploymentFailures)
	writerlease.EnsureMap(&st.CardWakes)
	writerlease.EnsureMap(&st.Queue)
	writerlease.EnsureMap(&st.Hops)
	writerlease.EnsureMap(&st.SupervisePending)
	writerlease.EnsureMap(&st.LegacyBackground)
	writerlease.EnsureMap(&st.Spawned)
	writerlease.EnsureMap(&st.Spoke)
	writerlease.EnsureMap(&st.Later)
	writerlease.EnsureMap(&st.LaterSends)
	writerlease.EnsureMap(&st.Handed)
	change(&st)
	s.relays.StopHolds()
	if store := s.store(); store != nil {
		if err := store.PutSetting(context.Background(), relayStateKey, st); err != nil {
			t.Fatalf("store the relay state: %v", err)
		}
		s.relays = testRelayLedger(s, relayHosts(s))
	} else {
		hosts := relayHosts(s)
		hosts.Persistence = &seededRelay{relayPersistence: relayPersistence{s}, st: &st}
		s.relays = testRelayLedger(s, hosts)
	}
	if !s.relays.EnsureLoaded(context.Background()) {
		t.Fatal("the relay state does not load")
	}
	if err := s.relays.ImportMemory(1, memory); err != nil {
		t.Fatal(err)
	}
}

// seededRelay is the store of a service without one, for the one load that finds st.
type seededRelay struct {
	relayPersistence
	st *savedRelay
}

func (p *seededRelay) RelayStorage() relay.Storage {
	if p.st != nil {
		return p
	}
	return p.relayPersistence.RelayStorage()
}

func (p *seededRelay) Setting(_ context.Context, _ string, out any) (bool, error) {
	raw, err := json.Marshal(p.st)
	if err != nil {
		return false, err
	}
	p.st = nil
	return true, json.Unmarshal(raw, out)
}

func (p *seededRelay) PutSetting(context.Context, string, any) error { return nil }
