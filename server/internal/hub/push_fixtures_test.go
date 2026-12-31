package hub

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Fixtures of the tests that wire a real hub to its pusher. They make the pusher as runHub does, with the hub's own
// facts, and read it only through what the hub itself uses; the rules inside are tested in hub/push.

// testPush gives h a pusher made with h's own facts and an in-memory store, changed by edit. It replaces the pusher h
// had, with its devices.
func testPush(h *Hub, edit ...func(*push.Config)) *Hub {
	w := wiringOf(h)
	w.settings = newGradingStore()
	c := push.Config{
		Store: w.settings, Relay: &http.Client{Transport: w}, Now: w.now,
		Gate: h.quiesce.writeGate(), HeldContext: withQuiesceHeld, Life: h.deployCtx, Workers: &h.nodeWorkers,
		HubID: h.hubID, UserLang: h.userLang, UserLoc: h.userLocation,
		Attention:     func() *assistantwire.Attention { return h.assistantProfile().Attention },
		DesktopOnline: func() bool { return w.onDesktop(h) }, DesktopOpen: h.desktopOpen,
		Revoked: h.devtok.devices.Revoked, DRQuarantined: h.admin.dr.Quarantined,
		OnZeroAccepted: h.pushZeroAccepted, Traffic: w.note, Identity: trafficIdentity,
	}
	for _, e := range edit {
		e(&c)
	}
	h.push = push.NewPusher(c)
	return h
}

// gradingStoreOf is the in-memory store testPush gave h's pusher.
func gradingStoreOf(h *Hub) *gradingStore { return wiringOf(h).settings }

func withStore(s push.Store) func(*push.Config) { return func(c *push.Config) { c.Store = s } }

func withWebStore(s pushapp.WebPushStore) func(*push.Config) {
	return func(c *push.Config) { c.WebStore = s }
}

func withAPNs(key *apns.Client) func(*push.Config) { return func(c *push.Config) { c.APNs = key } }

// quickRetries tries a push again without the wait between two tries.
func quickRetries(c *push.Config) { c.Sleep = func(time.Duration) {} }

// pushWiring is what a test changes around a hub's pusher while it runs: its clock, the network to the relays, whether
// a desktop is online, and who watches its push outcomes.
type pushWiring struct {
	settings *gradingStore // the pusher's store unless the test gave another
	mu       sync.Mutex
	clock    func() time.Time
	relay    http.RoundTripper
	desktop  func() bool
	watch    []func(push.TrafficEvent)
	sending  int // attempts not answered yet
}

var pushWirings sync.Map

func wiringOf(h *Hub) *pushWiring {
	w, _ := pushWirings.LoadOrStore(h, &pushWiring{relay: apns.NewTransport()})
	return w.(*pushWiring)
}

func (w *pushWiring) now() time.Time {
	w.mu.Lock()
	clock := w.clock
	w.mu.Unlock()
	if clock == nil {
		return time.Now()
	}
	return clock()
}

func (w *pushWiring) onDesktop(h *Hub) bool {
	w.mu.Lock()
	desktop := w.desktop
	w.mu.Unlock()
	if desktop == nil {
		return h.desktopOnline()
	}
	return desktop()
}

func (w *pushWiring) RoundTrip(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	relay := w.relay
	w.mu.Unlock()
	return relay.RoundTrip(r)
}

func (w *pushWiring) note(e push.TrafficEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e.Action == "attempt" {
		w.sending++
	} else {
		w.sending--
	}
	for _, fn := range w.watch {
		fn(e)
	}
}

func onPush(h *Hub, fn func(push.TrafficEvent)) {
	w := wiringOf(h)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.watch = append(w.watch, fn)
}

func pushNow(h *Hub) time.Time { return wiringOf(h).now() }

func setPushClock(h *Hub, clock func() time.Time) {
	w := wiringOf(h)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clock = clock
}

// setGradingClock stops the pusher's clock at at, until moveGradingClock.
func setGradingClock(h *Hub, at time.Time) {
	at = at.UTC()
	setPushClock(h, func() time.Time { return at })
}

func moveGradingClock(h *Hub, at time.Time) { setGradingClock(h, at) }

func setRelay(h *Hub, relay http.RoundTripper) {
	w := wiringOf(h)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.relay = relay
}

func setDesktopOnline(h *Hub, online func() bool) {
	w := wiringOf(h)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.desktop = online
}

// setAttention has the assistant report mode, in force for d from the pusher's clock (focus: immersive's matter).
func setAttention(h *Hub, mode string, d time.Duration, focus *assistantwire.AttentionFocus) {
	h.assistant.mu.Lock()
	defer h.assistant.mu.Unlock()
	p := assistantwire.Profile{}
	if h.assistant.profile != nil {
		p = *h.assistant.profile
	}
	p.Attention = &assistantwire.Attention{Mode: mode, Until: pushNow(h).Add(d), SetBy: assistantwire.AttentionByUser, Focus: focus}
	h.assistant.profile = &p
}

// newPusher is a pusher on its own, of no hub.
func newPusher(store push.Store, logf func(string, ...any)) *push.Pusher {
	return push.NewPusher(push.Config{Store: store, Relay: push.RelayClient(), Logf: logf})
}

// gradingAttempts counts APNs alert attempts (Live Activity pushes use a different type).
func gradingAttempts(h *Hub) *int {
	n := 0
	onPush(h, func(e push.TrafficEvent) {
		if e.Route == "apns" && e.Action == "attempt" {
			n++
		}
	})
	return &n
}

func pushAttempts(h *Hub) *atomic.Int64 {
	n := new(atomic.Int64)
	onPush(h, func(e push.TrafficEvent) {
		if e.Action == "attempt" && e.Source != "liveactivity" {
			n.Add(1)
		}
	})
	return n
}

// apnsKeyFor is an APNs key whose pushes handler answers.
func apnsKeyFor(t testing.TB, handler http.Handler) *apns.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	c := apns.NewWithKey(apns.Config{KeyID: "K", TeamID: "T", Topic: "app.example"}, key)
	c.Base = srv.URL
	return c
}

func register(p *push.Pusher, d push.Device) error { return p.RegisterContext(context.Background(), d) }

// setPrefs stores a device's notification settings (also for a device that has not registered a token yet).
func setPrefs(p *push.Pusher, id string, prefs push.NotifyPrefs) error {
	return setPrefsBy(p, id, "", prefs)
}

func setPrefsBy(p *push.Pusher, id, credential string, prefs push.NotifyPrefs) error {
	raw, err := json.Marshal(struct { // a patch keeps what it does not name: name what NotifyPrefs leaves out when empty
		push.NotifyPrefs
		Look  *assistantwire.FleetLook `json:"look"`
		Quiet map[string]any           `json:"quiet"`
	}{prefs, prefs.Look, map[string]any{"enabled": prefs.Quiet.Enabled, "start": prefs.Quiet.Start, "end": prefs.Quiet.End, "tz": prefs.Quiet.TZ}})
	if err != nil {
		return err
	}
	_, _, err = p.PatchPrefs(context.Background(), id, credential, raw, func(ids []string) []string { return ids })
	return err
}

func disablePushGradingForTest(t *testing.T, p *push.Pusher) {
	t.Helper()
	if err := p.SetGrading(context.Background(), false); err != nil {
		t.Fatal(err)
	}
}

// pushDone pushes an agent's finished turn to the devices wants picks (nil: all).
func pushDone(p *push.Pusher, machineID, machine, sessionID, title, text string, wants func(push.NotifyPrefs) bool) {
	p.SendLocalized(func(l i18n.Lang) map[string]any {
		return pushburst.DonePayloadIn(l, machineID, machine, sessionID, title, text)
	}, "", wants)
}

// pushCard pushes a card to the devices that take cards.
func pushCard(p *push.Pusher, ix proto.Interaction, machine string) {
	p.SendLocalized(func(l i18n.Lang) map[string]any { return pushburst.InteractionPayloadIn(l, ix, machine) }, ix.ID,
		push.Wants{Kind: "input"}.Takes())
}

// heldPushes is GET /api/v1/push/intercepts as the owner reads it.
func heldPushes(t *testing.T, h *Hub) []push.HeldPush {
	t.Helper()
	code, raw := gradingLayerHTTP(t, h, nil, http.MethodGet, "/api/v1/push/intercepts", "")
	var out struct {
		Intercepts []push.HeldPush `json:"intercepts"`
	}
	if err := json.Unmarshal(raw, &out); code != http.StatusOK || err != nil {
		t.Fatalf("GET intercepts: %d %s", code, raw)
	}
	return out.Intercepts
}

// gradingHub is a hub with one directly-pushed device and an in-memory settings store, so the ln mode switch and the
// held-push list persist like hub_settings.
func gradingHub(t *testing.T) (*Hub, *fakeAPNs) {
	t.Helper()
	f := &fakeAPNs{gone: map[string]bool{}}
	h := &Hub{}
	setGradingClock(h, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
	testPush(h, withAPNs(apnsKeyFor(t, f)))
	if err := register(h.push, push.Device{DeviceID: "phone", Name: "phone", APNSToken: "tok-phone", Topic: "app.example"}); err != nil {
		t.Fatal(err)
	}
	if err := setPrefs(h.push, "phone", push.NotifyPrefs{Input: true, Done: push.DoneAlways}); err != nil {
		t.Fatal(err)
	}
	return h, f
}

// directHub is a test hub whose one phone is pushed with the hub's own key, answered by apnsHandler.
func directHub(t *testing.T, apnsHandler http.Handler) *Hub {
	t.Helper()
	h := newTestHub(t)
	testPush(h, withAPNs(apnsKeyFor(t, apnsHandler)), quickRetries)
	if err := register(h.push, push.Device{DeviceID: "phone", Name: "phone", APNSToken: "devtok", Topic: "app.example"}); err != nil {
		t.Fatal(err)
	}
	return h
}

func newPushRevokeTestHub(t *testing.T) (*Hub, *pushRevokeRaceStore) {
	t.Helper()
	h := newTestHub(t)
	store := &pushRevokeRaceStore{meshStore: newMeshStore()}
	h.store = store
	testPush(h, withStore(store), func(c *push.Config) { c.WebStore = store })
	return h, store
}

// waitPushes waits until every push on its way was answered.
func waitPushes(t *testing.T, h *Hub) {
	t.Helper()
	w := wiringOf(h)
	eventually(t, 5*time.Second, "the pushes on their way to be answered", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.sending == 0
	})
}

// notifyDone delivers an agent's finished turn, a reply reminder or, for kind "assistant", a notice about the
// conversation.
func (h *Hub) notifyDone(owner, kind, machineID, machine, sessionID, title, text string, wants push.Wants) {
	n := assistantwire.Notification{Kind: assistantwire.NotifyPush, DeviceID: machineID, Subtitle: machine, SessionID: sessionID, Title: title, Body: text}
	if kind == "done" {
		n.Kind, n.TookMS, n.LongMS = assistantwire.NotifyDone, wants.Took.Milliseconds(), wants.Long.Milliseconds()
	}
	if _, err := h.deliverPushFrom(cmp.Or(owner, assistantwire.AssistantID), n); err != nil {
		panic(err)
	}
}

func (h *Hub) notifyReply(owner, machineID, machine, sessionID, title, text string) {
	h.notifyReplyKeyed(owner, machineID, machine, sessionID, title, text, "")
}

func (h *Hub) notifyReplyKeyed(owner, machineID, machine, sessionID, title, text, key string) string {
	return h.heldBy(owner, assistantwire.Notification{Kind: assistantwire.NotifyReply, DeviceID: machineID, Subtitle: machine, SessionID: sessionID, Title: title, Body: text, RelatedKey: key})
}

func (h *Hub) notifyDecide(owner, machineID, machine, sessionID, title, text string, todo assistantwire.NotifyTodo) {
	h.heldBy(owner, assistantwire.Notification{Kind: assistantwire.NotifyDecide, DeviceID: machineID, Subtitle: machine, SessionID: sessionID, Title: title, Body: text, Todo: &todo})
}

func (h *Hub) notifyInteraction(owner string, ix proto.Interaction, machine string, linkCovered bool) {
	h.notifyInteractionAt(owner, ix, machine, linkCovered, "", "")
}

// notifyInteractionAt reports ix pending as owner's, then asks for its push.
func (h *Hub) notifyInteractionAt(owner string, ix proto.Interaction, machine string, linkCovered bool, level, key string) {
	ix.Manager = cmp.Or(owner, assistantwire.AssistantID)
	h.reported.cards.Announce(ix)
	h.heldBy(owner, assistantwire.Notification{Kind: assistantwire.NotifyInput, Interaction: &ix, Subtitle: machine, LinkCovered: linkCovered, Level: level, RelatedKey: key})
}

// heldBy delivers n for owner and says what held it back.
func (h *Hub) heldBy(owner string, n assistantwire.Notification) string {
	out, err := h.deliverPushFrom(cmp.Or(owner, assistantwire.AssistantID), n)
	if err != nil {
		panic(err)
	}
	return out.Held
}

// deliverPush delivers what the assistant the hub starts asks.
func (h *Hub) deliverPush(n assistantwire.Notification) error {
	_, err := h.deliverPushFrom(assistantwire.AssistantID, n)
	return err
}

// The values the hub's apps, extensions and stores read, written out: a renamed constant must not change them.
const (
	interceptReasonP1             = "ln_p1_held"
	interceptReasonP2             = "ln_p2_silent"
	interceptReasonDedup          = "ln_dedup_12h"
	interceptReasonBurstCap       = "burst_cap"
	interceptReasonMuted          = "muted"
	interceptReasonNotifyCooldown = "ln_notify_cooldown_10m"

	pushGradingBaseSettingKey = "hub.push_grading"
	gradingSwitchMirrorKey    = "hub.ln_mode"
	heldPushesSettingKey      = "hub.ln_intercepts"
	pushSentSettingKey        = "hub.push_sent"
)

// notifyWSFrom shows an alert on the connected screens alone, as a delivery does once the devices were pushed.
func (h *Hub) notifyWSFrom(manager, kind string, build push.Localized, wants func(push.NotifyPrefs) bool, rule push.QuietRule, required ...string) push.Reach {
	return h.notifyLive(push.LiveNotice{Manager: manager, Kind: kind, Build: build, Wants: wants, Quiet: rule, Features: required}, nil)
}

func (h *Hub) deliverNotify(in extwire.NotifyRequest, machine, extID, manager string) (wire.NotifyResult, error) {
	return h.notices().DeliverRequest(in, machine, extID, manager, nil)
}

func (h *Hub) pushGradingRoutes(api *http.ServeMux) {
	h.pushGradingLegacyRoutes(api)
	push.RegisterGradingRoutes(api, h.pushGradingDeps())
}
