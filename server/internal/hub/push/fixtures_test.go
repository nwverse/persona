package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// desk is the least that stands around a Pusher in this package's tests: every conversation but the assistant's main
// one is the caller's, nothing is muted and no screen is connected. The real sockets, bus, mutes, managers and routes are tested in the hub package.
type desk struct {
	push    *Pusher
	quiesce *pauseGate
	// readers are the extensions allowed to read held pushes; main is the assistant's main conversation.
	readers     []string
	mainMachine string
	mainSession string
	// live, when set, takes the notices for the connected screens.
	live func(LiveNotice) Reach

	mu    sync.Mutex
	cards map[string]proto.Interaction
}

func newPusher(store Store, logf func(string, ...any)) *Pusher {
	return NewPusher(Config{Store: store, Relay: RelayClient(), Logf: logf})
}

func deskOf(p *Pusher) *desk {
	gate := &pauseGate{}
	p.gate = gate.writeGate()
	return &desk{push: p, quiesce: gate, cards: map[string]proto.Interaction{}}
}

func newDesk(t testing.TB) *desk {
	t.Helper()
	h := deskOf(newPusher(nil, func(string, ...any) {}))
	h.push.hubID = h.hubID
	return h
}

func (h *desk) hubID() string { return "hub-under-test" }

// pauseGate is a write gate a test pauses.
type pauseGate struct {
	mu     sync.Mutex
	paused bool
}

func (g *pauseGate) writeGate() pushapp.WriteGate {
	return pushapp.NewWriteGate(nil, func(onPaused func()) bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.paused && onPaused != nil {
			onPaused()
		}
		return !g.paused
	}, func() {})
}

func (g *pauseGate) pause(context.Context) error { g.set(true); return nil }
func (g *pauseGate) resume()                     { g.set(false) }

func (g *pauseGate) set(paused bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paused = paused
}

func (h *desk) card(id string) (proto.Interaction, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ix, ok := h.cards[id]
	return ix, ok
}

func (h *desk) announce(ix proto.Interaction) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cards[ix.ID] = ix
}

// screen connects one screen of the phone and returns the frames it is shown, picked by Pusher.Choice and encoded as a
// ws_notify socket gets them.
func (h *desk) screen() <-chan []byte {
	out := make(chan []byte, 8)
	h.live = func(n LiveNotice) Reach {
		_, encode := pushburst.Messages(n.Kind, n.Build)
		ok, quiet := h.push.Choice(n)("phone", "phone")
		if !ok {
			return Reach{Reachable: 1}
		}
		out <- encode(i18n.Default, quiet)
		return Reach{Selected: 1, Reachable: 1, Delivered: true}
	}
	return out
}

// takeFleetInteractionsFrom makes list the pending cards of manager owner.
func (h *desk) takeFleetInteractionsFrom(owner string, list []proto.Interaction) {
	for _, ix := range list {
		ix.Manager = owner
		h.announce(ix)
	}
}

// owns: every conversation is the asking manager's but the assistant's main one.
func (h *desk) owns(manager, _, session string) bool {
	return h.mainSession == "" || session != h.mainSession || NormalizeManager(manager) == assistantwire.AssistantID
}

func (h *desk) isMain(manager, machine, session string) bool {
	return h.mainSession != "" && NormalizeManager(manager) == assistantwire.AssistantID && machine == h.mainMachine && session == h.mainSession
}

func (h *desk) notices() Notices {
	return h.push.Notices(NoticeHost{
		OwnsRef:           h.owns,
		RefMuted:          func(string, string, string) bool { return false },
		SessionMuted:      func(string, string) bool { return false },
		Card:              h.card,
		MainConversation:  h.isMain,
		ModuleOff:         func(string, string) bool { return false },
		LinkDesktopOnline: func(string) bool { return false },
		AgentFinished:     func(string, string, string, string, string) {},
		AgentNeedsYou:     func(string, string, proto.Interaction, string) {},
		Live: func(n LiveNotice) Reach {
			if h.live == nil {
				return Reach{}
			}
			return h.live(n)
		},
		OfferHeadset: func(HeadsetCard, LiveNotice, func(Headset)) (Reach, bool) { return Reach{}, false },
	})
}

func (h *desk) deliverPushFrom(from string, n assistantwire.Notification) (*Outcome, error) {
	return h.notices().Deliver(from, n)
}

func (h *desk) deliverPush(n assistantwire.Notification) error {
	_, err := h.deliverPushFrom(assistantwire.AssistantID, n)
	return err
}

func (h *desk) deliverNotify(in extwire.NotifyRequest, machine, extID, manager string) (wire.NotifyResult, error) {
	return h.notices().DeliverRequest(in, machine, extID, manager, nil)
}

func (h *desk) notifyInteraction(owner string, ix proto.Interaction, machine string, linkCovered bool) {
	h.notifyInteractionAt(owner, ix, machine, linkCovered, "", "")
}

func (h *desk) notifyInteractionAt(owner string, ix proto.Interaction, machine string, linkCovered bool, level, key string) {
	h.notices().interaction(owner, assistantwire.Notification{Subtitle: machine, LinkCovered: linkCovered, Level: level, RelatedKey: key}, ix)
}

func (h *desk) notifyReplyKeyed(owner, machineID, machine, sessionID, title, text, key string) string {
	return h.notices().reply(owner, assistantwire.Notification{DeviceID: machineID, Subtitle: machine, SessionID: sessionID, Title: title, Body: text, RelatedKey: key}).Held
}

func (h *desk) notifyReply(owner, machineID, machine, sessionID, title, text string) {
	h.notifyReplyKeyed(owner, machineID, machine, sessionID, title, text, "")
}

func (h *desk) notifyDecideKeyed(owner, machineID, machine, sessionID, title, text string, todo assistantwire.NotifyTodo, key string) string {
	return h.notices().decide(owner, assistantwire.Notification{DeviceID: machineID, Subtitle: machine, SessionID: sessionID, Title: title, Body: text, RelatedKey: key}, todo).Held
}

func (h *desk) notifyDecide(owner, machineID, machine, sessionID, title, text string, todo assistantwire.NotifyTodo) {
	h.notifyDecideKeyed(owner, machineID, machine, sessionID, title, text, todo, "")
}

// resolve is a card that is over, as the hub tells the pusher.
func (h *desk) resolve(id string, at time.Time) {
	h.mu.Lock()
	delete(h.cards, id)
	h.mu.Unlock()
	h.push.Withdraw(id, at)
	h.push.ResolvedPushOver(id)
}

func announcePending(t *testing.T, h *desk, ix proto.Interaction) {
	t.Helper()
	h.announce(ix)
}

func reportResolved(_ *testing.T, h *desk, id, _ string) { h.resolve(id, time.Time{}) }

func reportResolvedAt(_ *testing.T, h *desk, id string, at time.Time) { h.resolve(id, at) }

// codeOtherManager is the hub's refusal of another manager's conversation.
const codeOtherManager = "other_manager"

func requireThat(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

// caller is who a request to the grading routes comes from; without one it is the owner's own token.
type caller struct {
	Extension, Manager string
	extensionToken     bool
}

type callerKey struct{}

func extPrincipal(manager string) *caller { return &caller{Manager: manager, extensionToken: true} }

func extGradingPrincipal(manager, ext string) *caller {
	return &caller{Extension: ext, Manager: manager, extensionToken: true}
}

func (h *desk) pushGradingRoutes(api *http.ServeMux) {
	who := func(r *http.Request) caller { c, _ := r.Context().Value(callerKey{}).(caller); return c }
	deps := h.push.GradingRoutes(GradingHost{
		Principal: func(r *http.Request) Principal {
			c := who(r)
			return Principal{ExtensionToken: c.extensionToken, FullCredential: !c.extensionToken, Extension: c.Extension, Manager: c.Manager}
		},
		NamedManager:           func(r *http.Request) string { return r.URL.Query().Get("manager") },
		InterceptReaderAllowed: func(r *http.Request) bool { return slices.Contains(h.readers, who(r).Extension) },
		RejectOtherManager: func(w http.ResponseWriter) {
			writeErrCode(w, http.StatusForbidden, codeOtherManager, errors.New("another manager's"))
		},
		OwnsRef:          h.owns,
		MainConversation: h.isMain,
		SetGrading:       h.push.SetGrading,
		AssistantUpdated: func() {},
	})
	RegisterGradingRoutes(api, deps)
	api.HandleFunc("GET /api/v1/push/ln-mode", func(w http.ResponseWriter, r *http.Request) { GetGrading(w, r, deps) })
	api.HandleFunc("PUT /api/v1/push/ln-mode", func(w http.ResponseWriter, r *http.Request) { PutGrading(w, r, deps) })
}

func gradingLayerHTTP(t *testing.T, h *desk, p *caller, method, target, body string) (int, []byte) {
	t.Helper()
	mux := http.NewServeMux()
	h.pushGradingRoutes(mux)
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if p != nil {
		r = r.WithContext(context.WithValue(r.Context(), callerKey{}, *p))
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w.Code, w.Body.Bytes()
}

func statsRequest(t *testing.T, h *desk, p *caller, target string) (int, []byte) {
	t.Helper()
	return gradingLayerHTTP(t, h, p, http.MethodGet, target, "")
}

func mainGradingProfile(h *desk) { h.mainMachine, h.mainSession = "mac", "main-conv" }

// attachAPNs gives p its own APNs key, answered by handler.
func attachAPNs(t testing.TB, p *Pusher, handler http.Handler) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	t.Cleanup(p.sends.Wait) // before srv.Close (cleanups run last first): a post still on its way logs to this test
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p.direct = apns.NewWithKey(apnsConfig{KeyID: "K", TeamID: "T", Topic: "app.example"}, key)
	p.direct.Base = srv.URL
}

func testLive(t *testing.T) (*desk, *fakeAPNs) {
	t.Helper()
	h := newDesk(t)
	f := &fakeAPNs{gone: map[string]bool{}}
	attachAPNs(t, h.push, f)
	h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "devtok", Topic: "app.example"})
	return h, f
}

func localizedHub(t *testing.T) (*desk, *fakeAPNs, *atomic.Int64) {
	t.Helper()
	h, f := testLive(t)
	disablePushGradingForTest(t, h.push)
	if err := h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "devtok", Topic: "app.example", Locale: "ja"}); err != nil {
		t.Fatal(err)
	}
	return h, f, pushAttempts(h)
}

func macHub(t *testing.T) (*desk, *fakeAPNs) {
	t.Helper()
	h, f := testLive(t)
	h.push.register(Device{DeviceID: "mac", Name: "mac", Kind: kindMac, APNSToken: "mactok", Topic: "app.example"})
	return h, f
}

// decideHub is a desk whose phone takes "Needs you" pushes only when input is on.
func decideHub(t *testing.T, input bool) (*desk, *fakeAPNs) {
	t.Helper()
	f := &fakeAPNs{gone: map[string]bool{}}
	h := newDesk(t)
	attachAPNs(t, h.push, f)
	h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "tok-phone", Topic: "app.example"})
	if err := h.push.setPrefs("phone", NotifyPrefs{Input: input, Done: DoneOff}); err != nil {
		t.Fatal(err)
	}
	return h, f
}

// gradingHub is a pusher with one directly-pushed device and an in-memory settings store, so the ln mode switch and the
// held-push list persist like hub_settings. The pusher is built with no store (device registration needs no
// database in tests); the settings store is attached before the ln-mode state loads.
func gradingHub(t *testing.T) (*desk, *fakeAPNs) {
	t.Helper()
	f := &fakeAPNs{gone: map[string]bool{}}
	p := newPusher(nil, t.Logf)
	attachAPNs(t, p, f)
	p.store = newGradingStore()
	p.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "tok-phone", Topic: "app.example"})
	if err := p.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneAlways}); err != nil {
		t.Fatal(err)
	}
	h := deskOf(p)
	setGradingClock(h, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
	return h, f
}

// disablePushGradingForTest turns push grading off for tests of deliveries it would hold, with or without a store.
func disablePushGradingForTest(t *testing.T, p *Pusher) {
	t.Helper()
	if p.store != nil {
		if err := p.SetGrading(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		return
	}
	sw, cache := p.gradingRuntimes()
	sw.Override(false, true)
	cache.invalidate()
}

// onAttempt runs fn for every push attempt counted, beside what already counts them.
func onAttempt(h *desk, fn func(TrafficEvent)) {
	record := h.push.traffic
	h.push.traffic = func(e TrafficEvent) {
		if record != nil {
			record(e)
		}
		if e.Action == "attempt" {
			fn(e)
		}
	}
}

// gradingAttempts counts APNs alert attempts (Live Activity pushes use a different type).
func gradingAttempts(h *desk) *int {
	n := 0
	h.push.traffic = func(e TrafficEvent) {
		if e.Route == "apns" && e.Action == "attempt" {
			n++
		}
	}
	return &n
}

func decidePushAttempts(h *desk) *atomic.Int64 {
	n := new(atomic.Int64)
	onAttempt(h, func(e TrafficEvent) {
		if e.Route == "apns" {
			n.Add(1)
		}
	})
	return n
}

func pushAttempts(h *desk) *atomic.Int64 {
	n := new(atomic.Int64)
	onAttempt(h, func(e TrafficEvent) {
		if e.Source != "liveactivity" {
			n.Add(1)
		}
	})
	return n
}

// moveGradingClock sets the clock setGradingClock made.
func moveGradingClock(h *desk, at time.Time) {
	c, _ := gradingClocks.Load(h.push)
	c.(*atomic.Int64).Store(at.UnixNano())
}

var gradingClocks sync.Map

// setGradingClock points the pusher's clock at a fixed time behind an atomic: the background refresh reads it while the
// test moves it.
func setGradingClock(h *desk, at time.Time) {
	var clock atomic.Int64
	clock.Store(at.UnixNano())
	h.push.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	gradingClocks.Store(h.push, &clock)
}

// gradingNotifyBusCall delivers n and returns notify.request's JSON answer for it.
func gradingNotifyBusCall(t *testing.T, h *desk, n assistantwire.Notification) map[string]any {
	t.Helper()
	out, err := h.deliverPushFrom(assistantwire.AssistantID, n)
	if err != nil {
		t.Fatalf("notify.request: %v", err)
	}
	raw, _ := json.Marshal(pushburst.NotifyAnswer(out))
	var res map[string]any
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// notifyOverBus delivers n as notify.request does.
func notifyOverBus(t *testing.T, h *desk, n assistantwire.Notification) {
	t.Helper()
	if err := h.deliverPush(n); err != nil {
		t.Fatalf("notify.request %s %s: %v", n.Kind, n.ID, err)
	}
}

// Shortcuts the tests use: they build the same payloads and write the same rows as the deliveries they stand for.

func (p *Pusher) notifyDone(machineID, machine, sessionID, title, text string, wants func(NotifyPrefs) bool) {
	p.SendLocalized(func(l i18n.Lang) map[string]any { return donePayloadIn(l, machineID, machine, sessionID, title, text) }, "", wants)
}

func (p *Pusher) notifyInteraction(ix proto.Interaction, machine string) {
	p.SendLocalized(func(l i18n.Lang) map[string]any { return pushburst.InteractionPayloadIn(l, ix, machine) }, ix.ID, func(p NotifyPrefs) bool { return p.Input })
}

// setPrefs stores a device's notification settings (also for a device that has not registered a token yet).
func (p *Pusher) setPrefs(id string, prefs NotifyPrefs) error { return p.setPrefsBy(id, "", prefs) }

// deviceStore keeps device rows and settings in memory; the hooks run before the write they name.
type deviceStore struct {
	*gradingStore
	rowsMu       sync.Mutex
	rows         map[string]db.Device
	onUpsert     func(db.Device) error
	onDeleteHook func(id string)
}

func (s *deviceStore) UpsertDevice(_ context.Context, d db.Device) error {
	if s.onUpsert != nil {
		if err := s.onUpsert(d); err != nil {
			return err
		}
	}
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	s.rows[d.DeviceID] = d
	return nil
}

func (s *deviceStore) DeleteDevice(_ context.Context, id string) error {
	if s.onDeleteHook != nil {
		s.onDeleteHook(id)
	}
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	delete(s.rows, id)
	return nil
}

func (s *deviceStore) Devices(context.Context) ([]db.Device, error) {
	s.rowsMu.Lock()
	defer s.rowsMu.Unlock()
	var rows []db.Device
	for _, d := range s.rows {
		rows = append(rows, d)
	}
	return rows, nil
}

func newPushRevokeTestHub(t *testing.T) (*desk, *deviceStore) {
	t.Helper()
	store := &deviceStore{gradingStore: newGradingStore(), rows: map[string]db.Device{}}
	h := newDesk(t)
	h.push.store = store
	return h, store
}

func storeHasDevice(t *testing.T, store Store, id string) (db.Device, bool) {
	t.Helper()
	rows, err := store.Devices(context.Background())
	if err != nil {
		t.Fatalf("store.Devices: %v", err)
	}
	for _, d := range rows {
		if d.DeviceID == id {
			return d, true
		}
	}
	return db.Device{}, false
}

// waitLayerReconciled waits for the background layer reconciliation
// worker to become idle (for tests, without sleeping). It returns true when all
// queued reconciliations succeeded without deferred failures.
func (p *Pusher) waitLayerReconciled(ctx context.Context) bool {
	if p == nil {
		return true
	}
	rec := &p.layer
	for {
		rec.mu.Lock()
		running := rec.running
		pending := len(rec.pending)
		deferred := len(rec.deferred)
		ch := rec.idle
		rec.mu.Unlock()
		if !running {
			return pending == 0 && deferred == 0
		}
		if ch == nil {
			return false
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		}
	}
}
