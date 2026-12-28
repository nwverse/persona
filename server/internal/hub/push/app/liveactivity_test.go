package app_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/push/app"
)

// fakeLAStore is an in-memory LiveActivityStore with deterministic hooks (zero sleeps).
type fakeLAStore struct {
	mu       sync.Mutex
	rows     map[string]db.LiveActivity
	saveSeq  []db.LiveActivity
	claimed  map[string]time.Time
	due      map[string]time.Time
	events   []string
	onSave   func(db.LiveActivity)
	onHold   func(device string, asOf time.Time, hold time.Duration)
	onClaim  func(device string, at time.Time)
	claimErr error
}

func newFakeLAStore() *fakeLAStore {
	return &fakeLAStore{
		rows:    map[string]db.LiveActivity{},
		claimed: map[string]time.Time{},
		due:     map[string]time.Time{},
	}
}

func (s *fakeLAStore) LiveActivities(context.Context) ([]db.LiveActivity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Values(s.rows)), nil
}

func (s *fakeLAStore) SaveLiveActivity(_ context.Context, v db.LiveActivity) error {
	s.mu.Lock()
	hook := s.onSave
	s.mu.Unlock()
	if hook != nil {
		hook(v)
	}
	s.mu.Lock()
	s.rows[v.DeviceID] = v
	s.saveSeq = append(s.saveSeq, v)
	s.events = append(s.events, "save:"+v.DeviceID+":"+v.PushToken)
	s.mu.Unlock()
	return nil
}

func (s *fakeLAStore) ClaimLiveActivityStart(_ context.Context, device, startToken string, at time.Time, cooldown, maxAge time.Duration) (time.Time, bool, error) {
	s.mu.Lock()
	hook := s.onClaim
	err := s.claimErr
	s.mu.Unlock()
	if hook != nil {
		hook(device, at)
	}
	if err != nil {
		return time.Time{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, "claim:"+device)
	r := s.rows[device]
	if r.PushToStartToken != startToken || (r.PushToken != "" && at.Sub(r.StartedAt) < maxAge) {
		return time.Time{}, false, nil
	}
	if due := s.due[device]; at.Before(due) {
		return due, false, nil
	}
	s.claimed[device] = at
	s.due[device] = at.Add(cooldown)
	return s.due[device], true, nil
}

func (s *fakeLAStore) HoldLiveActivityStart(_ context.Context, device string, asOf time.Time, hold time.Duration) (bool, error) {
	s.mu.Lock()
	hook := s.onHold
	s.mu.Unlock()
	if hook != nil {
		hook(device, asOf, hold)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, "hold:"+device+":"+hold.String())
	at, ok := s.claimed[device]
	if !ok || at.After(asOf) || s.due[device].Equal(at.Add(hold)) {
		return false, nil
	}
	s.due[device] = at.Add(hold)
	return true, nil
}

type recordedPush struct {
	device   string
	token    string
	event    string
	priority string
	state    assistantwire.FleetState
}

// fakeLAHost models the narrow hub ports for standalone LiveActivities unit tests.
type fakeLAHost struct {
	mu          sync.Mutex
	clock       time.Time
	store       *fakeLAStore
	paused      bool
	inflight    int
	idle        chan struct{}
	workers     sync.WaitGroup
	fleet       assistantwire.FleetState
	stats       assistantwire.FleetStats
	from        string
	devices     map[string]db.Device
	epochs      app.EpochFence
	revoked     map[string]bool
	open        map[string]bool
	prefs       map[string]app.LiveActivityPrefs
	quiet       map[string]bool
	desktop     bool
	member      bool
	quarantined bool
	startResult app.StartResult
	pushes      []recordedPush
	pushCh      chan recordedPush
	broadcasts  []assistantwire.FleetState
	wakes       []map[string]bool
	onEndPush   func(device, token string)
}

func newFakeLAHost(t *testing.T) *fakeLAHost {
	t.Helper()
	return &fakeLAHost{
		clock:       time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC),
		store:       newFakeLAStore(),
		devices:     map[string]db.Device{},
		revoked:     map[string]bool{},
		open:        map[string]bool{},
		prefs:       map[string]app.LiveActivityPrefs{},
		quiet:       map[string]bool{},
		startResult: app.StartAccepted,
		pushCh:      make(chan recordedPush, 64),
	}
}

func (h *fakeLAHost) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clock
}

func (h *fakeLAHost) advance(d time.Duration) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clock = h.clock.Add(d)
	return h.clock
}

func (h *fakeLAHost) register(d db.Device, prefs app.LiveActivityPrefs) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, _ := json.Marshal(prefs)
	d.Prefs = raw
	h.devices[d.DeviceID] = d
	h.prefs[d.DeviceID] = prefs
	h.epochs.Advance(d.DeviceID)
}

func (h *fakeLAHost) forget(deviceID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.devices, deviceID)
	h.epochs.Advance(deviceID)
}

func (h *fakeLAHost) revoke(credential string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.revoked[credential] = true
}

func (h *fakeLAHost) pause() {
	h.mu.Lock()
	h.paused = true
	if h.inflight == 0 {
		h.mu.Unlock()
		return
	}
	ch := make(chan struct{})
	h.idle = ch
	h.mu.Unlock()
	<-ch
}

func (h *fakeLAHost) resume() {
	h.mu.Lock()
	h.paused = false
	h.mu.Unlock()
}

func (h *fakeLAHost) gate() app.WriteGate {
	return app.NewWriteGate(
		nil,
		func(onPaused func()) bool {
			h.mu.Lock()
			if h.paused {
				if onPaused != nil {
					onPaused()
				}
				h.mu.Unlock()
				return false
			}
			h.inflight++
			h.mu.Unlock()
			return true
		},
		func() {
			h.mu.Lock()
			h.inflight--
			if h.inflight == 0 && h.idle != nil {
				close(h.idle)
				h.idle = nil
			}
			h.mu.Unlock()
		},
	)
}

func (h *fakeLAHost) recordPush(d db.Device, token, priority string, payload map[string]any) {
	aps, _ := payload["aps"].(map[string]any)
	event, _ := aps["event"].(string)
	var st assistantwire.FleetState
	if raw, err := json.Marshal(aps["content-state"]); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	rec := recordedPush{device: d.DeviceID, token: token, event: event, priority: priority, state: st}
	h.mu.Lock()
	h.pushes = append(h.pushes, rec)
	h.mu.Unlock()
	select {
	case h.pushCh <- rec:
	default:
	}
}

func (h *fakeLAHost) newRuntime() *app.LiveActivities {
	return app.NewLiveActivities(app.LiveActivityConfig{
		Store: func() app.LiveActivityStore {
			h.mu.Lock()
			st := h.store
			h.mu.Unlock()
			if st == nil {
				return nil
			}
			return st
		},
		WriteGate: h.gate,
		SpawnWorker: func(fn func()) {
			h.workers.Add(1)
			go func() {
				defer h.workers.Done()
				fn()
			}()
		},
		FleetLive: func() (assistantwire.FleetState, assistantwire.FleetStats, string) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.fleet, h.stats, h.from
		},
		BroadcastFleet: func(st assistantwire.FleetState) {
			h.mu.Lock()
			h.broadcasts = append(h.broadcasts, st)
			h.mu.Unlock()
		},
		IsMember: func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.member
		},
		DRQuarantined: func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.quarantined
		},
		PhoneOpen: func(device string) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.open[device]
		},
		DesktopOnline: func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.desktop
		},
		Device: func(id string) (db.Device, bool) {
			h.mu.Lock()
			defer h.mu.Unlock()
			d, ok := h.devices[id]
			return d, ok
		},
		ListDevices: func() []db.Device {
			h.mu.Lock()
			defer h.mu.Unlock()
			return slices.Collect(maps.Values(h.devices))
		},
		Reachable: func(d db.Device) bool {
			return d.APNSToken != ""
		},
		DevicePrefs: func(raw json.RawMessage) app.LiveActivityPrefs {
			var p app.LiveActivityPrefs
			if len(raw) > 0 && json.Unmarshal(raw, &p) == nil {
				if p.IslandLeft == "" {
					p.IslandLeft = app.IslandSlotStatus
				}
				if p.IslandRight == "" {
					p.IslandRight = app.IslandSlotStatus
				}
				return p
			}
			return app.LiveActivityPrefs{LiveActivity: true, IslandLeft: app.IslandSlotStatus, IslandRight: app.IslandSlotStatus}
		},
		InQuiet: func(raw json.RawMessage) bool {
			return false
		},
		IsRevoked: func(cred string) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return cred != "" && h.revoked[cred]
		},
		DeviceRegSnapshot: func(id string) (app.RegSnapshot, bool) {
			h.mu.Lock()
			defer h.mu.Unlock()
			d, ok := h.devices[id]
			if !ok {
				return app.RegSnapshot{}, false
			}
			return app.NewRegSnapshot(d.Credential, d.CredentialID, h.epochs.Current(id)),
				h.revoked[d.Credential] || h.revoked[d.CredentialID]
		},
		RegistrationStale: func(device string, snap app.RegSnapshot) bool {
			if !snap.Present() {
				return false
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			d, ok := h.devices[device]
			return snap.Stale(func(c string) bool { return c != "" && h.revoked[c] }, ok, d.Credential, d.CredentialID, h.epochs.Current(device))
		},
		DevicesForCredential: func(credential string) (map[string]db.Device, map[string]app.RegSnapshot, map[string]struct{}) {
			h.mu.Lock()
			defer h.mu.Unlock()
			owned := map[string]db.Device{}
			snaps := map[string]app.RegSnapshot{}
			active := make(map[string]struct{}, len(h.devices))
			for id, d := range h.devices {
				active[id] = struct{}{}
				if d.Credential == credential || d.CredentialID == credential {
					owned[id] = d
					snaps[id] = app.NewRegSnapshot(d.Credential, d.CredentialID, h.epochs.Current(id))
				}
			}
			return owned, snaps, active
		},
		SendLiveActivity: func(d db.Device, token string, payload map[string]any, priority string, _ func()) <-chan struct{} {
			h.mu.Lock()
			hook := h.onEndPush
			h.mu.Unlock()
			aps, _ := payload["aps"].(map[string]any)
			if hook != nil && aps["event"] == "end" {
				hook(d.DeviceID, token)
			}
			h.recordPush(d, token, priority, payload)
			done := make(chan struct{})
			close(done)
			return done
		},
		SendStart: func(d db.Device, token string, payload map[string]any, _ func(), outcome func(app.StartResult)) <-chan struct{} {
			h.recordPush(d, token, "10", payload)
			h.mu.Lock()
			res := h.startResult
			h.mu.Unlock()
			if outcome != nil {
				outcome(res)
			}
			done := make(chan struct{})
			close(done)
			return done
		},
		WidgetDevices: func() []string {
			h.mu.Lock()
			defer h.mu.Unlock()
			var ids []string
			for id, d := range h.devices {
				if d.Kind != "mac" && d.Kind != "watch" && d.APNSToken != "" {
					ids = append(ids, id)
				}
			}
			slices.Sort(ids)
			return ids
		},
		WakeWidgets: func(ids map[string]bool) {
			h.mu.Lock()
			h.wakes = append(h.wakes, maps.Clone(ids))
			h.mu.Unlock()
		},
		Now:          h.now,
		StoreTimeout: time.Second,
	})
}

func TestLiveActivitiesCoalesceAndUrgentDirectPush(t *testing.T) {
	h := newFakeLAHost(t)
	prefs := app.LiveActivityPrefs{LiveActivity: true, LockDetails: false, IslandLeft: app.IslandSlotStatus, IslandRight: app.IslandSlotStatus}
	h.register(db.Device{DeviceID: "phone", Name: "Phone", APNSToken: "apns-1", Credential: "c1", CredentialID: "c1"}, prefs)
	la := h.newRuntime()
	t0 := h.now()
	la.Update("phone", func(v *db.LiveActivity) {
		v.ActivityID, v.PushToken, v.StartedAt = "act-1", "tok-1", t0
	})

	working1 := assistantwire.FleetState{Phase: "working", Working: 1, Items: []assistantwire.FleetItem{{ID: "m/a", Title: "api", Kind: "working"}}}
	nowFlag, schedFlag := la.OfferState(working1)
	if nowFlag || !schedFlag {
		t.Fatalf("ordinary first change: now=%v sched=%v, want false/true", nowFlag, schedFlag)
	}
	if next := la.Flush(working1, false, false); !next.IsZero() {
		t.Fatalf("first flush waited until %v", next)
	}
	if p := <-h.pushCh; p.event != "update" || p.priority != "5" || p.state.Working != 1 {
		t.Fatalf("first push = %+v", p)
	}

	// Ordinary change inside FleetMinGap is deferred until t0 + FleetMinGap.
	h.advance(5 * time.Second)
	working2 := assistantwire.FleetState{Phase: "working", Working: 2, Items: []assistantwire.FleetItem{{ID: "m/a", Title: "api", Kind: "working"}}}
	if next := la.Flush(working2, false, false); !next.Equal(t0.Add(app.FleetMinGap)) {
		t.Fatalf("throttled next = %v, want %v", next, t0.Add(app.FleetMinGap))
	}
	select {
	case unexpected := <-h.pushCh:
		t.Fatalf("throttled change pushed early: %+v", unexpected)
	default:
	}

	// Urgent change (NeedsYou) bypasses FleetMinGap and strips buttons when LockDetails is false.
	h.advance(2 * time.Second)
	urgent := assistantwire.FleetState{
		Phase:    "needsYou",
		NeedsYou: 1,
		Working:  2,
		Items:    []assistantwire.FleetItem{{ID: "m/b", Title: "deploy", Kind: "permission", Interaction: "ix-1", Since: 1}},
	}
	nowFlag, schedFlag = la.OfferState(urgent)
	if !nowFlag || schedFlag {
		t.Fatalf("urgent change offer: now=%v sched=%v, want true/false", nowFlag, schedFlag)
	}
	if next := la.Flush(urgent, true, false); !next.IsZero() {
		t.Fatalf("urgent flush returned next=%v", next)
	}
	p := <-h.pushCh
	if p.priority != "10" || p.state.NeedsYou != 1 || p.state.Working != 2 || p.state.Items[0].Interaction != "" {
		t.Fatalf("urgent push = %+v, want prio=10 needsYou=1 stripped interaction", p)
	}

	// Enabling LockDetails refreshes the device bypassing FleetMinGap.
	afterPrefs := prefs
	afterPrefs.LockDetails = true
	h.mu.Lock()
	h.fleet = urgent
	h.mu.Unlock()
	h.register(db.Device{DeviceID: "phone", Name: "Phone", APNSToken: "apns-1", Credential: "c1", CredentialID: "c1"}, afterPrefs)
	la.SettingsChanged("phone", prefs, afterPrefs)
	if !la.ResendPending("phone") {
		t.Fatal("SettingsChanged did not mark resend pending")
	}
	la.Flush(urgent, false, false, "phone")
	p = <-h.pushCh
	if !p.state.Details || p.state.Items[0].Interaction != "ix-1" {
		t.Fatalf("settings refresh push = %+v, want details=true interaction=ix-1", p)
	}
}

func TestLiveActivitiesClaimStartAndRetire(t *testing.T) {
	h := newFakeLAHost(t)
	prefs := app.LiveActivityPrefs{LiveActivity: true, IslandLeft: app.IslandSlotStatus, IslandRight: app.IslandSlotStatus}
	h.register(db.Device{DeviceID: "phone", Name: "Phone", APNSToken: "apns-1", Credential: "c1", CredentialID: "c1"}, prefs)
	h.register(db.Device{DeviceID: "mac", Name: "Mac", Kind: "mac", APNSToken: "apns-m", Credential: "c1", CredentialID: "c1"}, prefs)
	la := h.newRuntime()
	la.Update("phone", func(v *db.LiveActivity) { v.PushToStartToken = "p2s-1" })

	working := assistantwire.FleetState{Phase: "working", Working: 1}
	h.mu.Lock()
	h.fleet = working
	h.mu.Unlock()

	// Confirmed refusal lifts hold to FleetRefresh and arms repair + signal.
	h.mu.Lock()
	h.startResult = app.StartRefused
	h.mu.Unlock()
	la.Flush(working, false, false)
	if p := <-h.pushCh; p.event != "start" || p.token != "p2s-1" {
		t.Fatalf("start push = %+v", p)
	}
	if !la.RepairPending() {
		t.Fatal("refused start did not arm repair")
	}
	select {
	case <-la.Signal():
	default:
		t.Fatal("refused start did not wake signal")
	}
	h.store.mu.Lock()
	gotEvents := slices.Clone(h.store.events)
	h.store.mu.Unlock()
	if !slices.Contains(gotEvents, "hold:phone:"+app.FleetMaxAge.String()) || !slices.Contains(gotEvents, "hold:phone:"+app.FleetRefresh.String()) {
		t.Fatalf("expected FleetMaxAge hold then FleetRefresh lift on refusal, got %v", gotEvents)
	}

	// Phone reports an active token; Retire must wait until FleetMaxAge - FleetRetireBefore.
	startedAt := h.now()
	la.Update("phone", func(v *db.LiveActivity) {
		v.ActivityID, v.PushToken, v.StartedAt = "act-1", "tok-1", startedAt
	})
	h.advance(app.FleetMaxAge - app.FleetRetireBefore - time.Minute)
	la.Retire(h.now())
	if r, _ := la.Row("phone"); r.PushToken != "tok-1" {
		t.Fatalf("retired too early: %+v", r)
	}

	// Open phone is skipped by Retire.
	h.advance(2 * time.Minute)
	h.mu.Lock()
	h.open["phone"] = true
	h.mu.Unlock()
	la.Retire(h.now())
	if r, _ := la.Row("phone"); r.PushToken != "tok-1" {
		t.Fatalf("retired while phone open: %+v", r)
	}

	// Closed phone past threshold is retired and loses its token and episode marker.
	h.mu.Lock()
	h.open["phone"] = false
	h.mu.Unlock()
	la.Retire(h.now())
	if p := <-h.pushCh; p.event != "end" || p.token != "tok-1" || p.priority != "10" {
		t.Fatalf("retire end push = %+v", p)
	}
	r, _ := la.Row("phone")
	if _, started := la.StartedEpisode("phone"); r.PushToken != "" || started {
		t.Fatalf("post-retire row=%+v started=%v, want cleared", r, started)
	}

	// Legacy PhoneConnectedLater lifts hold for phone only, skipping mac.
	lifted := make(chan string, 4)
	h.store.mu.Lock()
	h.store.onHold = func(device string, _ time.Time, hold time.Duration) {
		if hold == app.FleetRefresh {
			lifted <- device
		}
	}
	h.store.mu.Unlock()
	la.PhoneConnectedLater("", "c1")
	select {
	case dev := <-lifted:
		if dev != "phone" {
			t.Fatalf("legacy PhoneConnectedLater lifted %q, want phone", dev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PhoneConnectedLater did not lift hold")
	}
	select {
	case extra := <-lifted:
		t.Fatalf("unexpected lift for %q (mac should be skipped)", extra)
	default:
	}

	// DR quarantine suppresses Flush and Tick.
	h.mu.Lock()
	h.quarantined = true
	h.mu.Unlock()
	la.Flush(assistantwire.FleetState{Phase: "needsYou", NeedsYou: 1}, true, true)
	la.Tick()
	select {
	case p := <-h.pushCh:
		t.Fatalf("DR quarantined pushed %+v", p)
	default:
	}
}

func TestLiveActivitiesPauseResumeHoldsAndSaves(t *testing.T) {
	t.Run("deferred hold drains before repair wake and concurrent claim", func(t *testing.T) {
		h := newFakeLAHost(t)
		prefs := app.LiveActivityPrefs{LiveActivity: true, IslandLeft: app.IslandSlotStatus, IslandRight: app.IslandSlotStatus}
		h.register(db.Device{DeviceID: "dev1", Name: "Phone", APNSToken: "apns-1", Credential: "c1", CredentialID: "c1"}, prefs)
		la := h.newRuntime()
		t0 := h.now()
		if err := la.UpdateContext(context.Background(), "dev1", func(v *db.LiveActivity) { v.PushToStartToken = "start-1" }); err != nil {
			t.Fatal(err)
		}
		// Seed an initial claim so HoldLiveActivityStart applies against it.
		if _, ok := la.ClaimStart(db.LiveActivity{DeviceID: "dev1", PushToStartToken: "start-1"}, t0); !ok {
			t.Fatal("initial claim failed")
		}
		afterCooldown := h.advance(app.FleetRefresh + time.Minute)
		h.store.mu.Lock()
		h.store.events = nil
		h.store.mu.Unlock()

		holdEntered := make(chan struct{})
		releaseHold := make(chan struct{})
		var holdOnce sync.Once
		h.store.mu.Lock()
		h.store.onHold = func(string, time.Time, time.Duration) {
			holdOnce.Do(func() {
				close(holdEntered)
				<-releaseHold
			})
		}
		h.store.mu.Unlock()

		// Pause writes: HoldStart, ClaimStart, and UpdateContext (without answering PushToken) must defer.
		h.pause()
		la.HoldStart(context.Background(), "dev1", t0, app.FleetMaxAge)
		if _, claimed := la.ClaimStart(db.LiveActivity{DeviceID: "dev1", PushToStartToken: "start-1"}, afterCooldown); claimed {
			t.Fatal("ClaimStart succeeded while paused")
		}
		if err := la.UpdateContext(context.Background(), "dev1", func(v *db.LiveActivity) { v.ActivityID = "paused-act" }); err != nil {
			t.Fatal(err)
		}
		h.store.mu.Lock()
		pausedCount := len(h.store.events)
		h.store.mu.Unlock()
		if pausedCount != 0 {
			t.Fatalf("writes occurred while paused: %v", h.store.events)
		}
		// Drain any Signal armed by UpdateContext before checking resume repair ordering.
		select {
		case <-la.Signal():
		default:
		}

		h.resume()
		la.ResumeWrites()
		select {
		case <-holdEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("deferred hold replay did not start on resume")
		}
		if la.RepairPending() {
			t.Fatal("repair was armed before deferred hold finished persisting")
		}

		// Concurrent ClaimStart must block behind deferred hold replay and then see the FleetMaxAge hold.
		claimDone := make(chan bool, 1)
		go func() {
			_, claimed := la.ClaimStart(db.LiveActivity{DeviceID: "dev1", PushToStartToken: "start-1"}, afterCooldown)
			claimDone <- claimed
		}()
		close(releaseHold)
		select {
		case claimed := <-claimDone:
			if claimed {
				t.Fatal("ClaimStart bypassed deferred FleetMaxAge hold")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent ClaimStart did not finish")
		}
		h.workers.Wait()

		if !la.RepairPending() {
			t.Fatal("repair was not armed after deferred hold persisted")
		}
		select {
		case <-la.Signal():
		default:
			t.Fatal("signal was not woken after deferred hold persisted")
		}
		h.store.mu.Lock()
		events := slices.Clone(h.store.events)
		lastRow := h.store.rows["dev1"]
		h.store.mu.Unlock()
		holdIdx := slices.Index(events, "hold:dev1:"+app.FleetMaxAge.String())
		claimIdx := slices.Index(events, "claim:dev1")
		if holdIdx < 0 || claimIdx < 0 || holdIdx > claimIdx {
			t.Fatalf("expected hold before claim, got %v", events)
		}
		if lastRow.ActivityID != "paused-act" {
			t.Fatalf("resumed save activity_id = %q, want paused-act", lastRow.ActivityID)
		}
	})

	t.Run("resumed save serializes with concurrent newer update so newer token wins", func(t *testing.T) {
		h := newFakeLAHost(t)
		prefs := app.LiveActivityPrefs{LiveActivity: true, IslandLeft: app.IslandSlotStatus, IslandRight: app.IslandSlotStatus}
		h.register(db.Device{DeviceID: "dev1", Name: "Phone", APNSToken: "apns-1", Credential: "c1", CredentialID: "c1"}, prefs)
		la := h.newRuntime()
		h.pause()
		if err := la.UpdateContext(context.Background(), "dev1", func(v *db.LiveActivity) { v.PushToken = "old-tok" }); err != nil {
			t.Fatal(err)
		}
		inOldSave := make(chan struct{})
		releaseOld := make(chan struct{})
		var once sync.Once
		h.store.mu.Lock()
		h.store.onSave = func(v db.LiveActivity) {
			if v.PushToken == "old-tok" {
				once.Do(func() {
					close(inOldSave)
					<-releaseOld
				})
			}
		}
		h.store.mu.Unlock()

		h.resume()
		la.ResumeWrites()
		select {
		case <-inOldSave:
		case <-time.After(2 * time.Second):
			t.Fatal("resumed save did not start")
		}
		newerDone := make(chan error, 1)
		go func() {
			newerDone <- la.UpdateContext(context.Background(), "dev1", func(v *db.LiveActivity) { v.PushToken = "new-tok" })
		}()
		// Release old save only after newer update is enqueued at generation >= 2.
		for la.SaveGeneration("dev1") < 2 {
			select {
			case err := <-newerDone:
				t.Fatalf("newer update finished before old save released: %v", err)
			default:
			}
		}
		close(releaseOld)
		select {
		case err := <-newerDone:
			if err != nil {
				t.Fatalf("newer updateContext failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("newer updateContext did not finish")
		}
		h.workers.Wait()
		h.store.mu.Lock()
		got := h.store.rows["dev1"].PushToken
		h.store.mu.Unlock()
		if got != "new-tok" {
			t.Fatalf("final persisted token = %q, want new-tok", got)
		}
	})
}

func TestLiveActivitiesStaleFenceAndCredentialTransferRace(t *testing.T) {
	h := newFakeLAHost(t)
	prefs := app.LiveActivityPrefs{LiveActivity: true, IslandLeft: app.IslandSlotStatus, IslandRight: app.IslandSlotStatus}
	h.register(db.Device{DeviceID: "dev1", Name: "Phone", APNSToken: "apns-1", Credential: "cred-old", CredentialID: "cred-old"}, prefs)
	h.register(db.Device{DeviceID: "dev-orphan", Name: "Orphan", APNSToken: "apns-o", Credential: "cred-old", CredentialID: "cred-old"}, prefs)
	h.register(db.Device{DeviceID: "dev-keep", Name: "Other", APNSToken: "apns-k", Credential: "cred-keep", CredentialID: "cred-keep"}, prefs)
	la := h.newRuntime()
	t0 := h.now()

	// Seed shared state and other devices.
	working := assistantwire.FleetState{Phase: "working", Working: 1, Assistant: true}
	la.Flush(working, false, false)
	wantLast, wantEp, wantEmpty, wantDone, wantAns := la.SharedState()

	if err := la.UpdateContext(context.Background(), "dev-orphan", func(v *db.LiveActivity) { v.PushToken = "orphan-tok" }); err != nil {
		t.Fatal(err)
	}
	if err := la.UpdateContext(context.Background(), "dev-keep", func(v *db.LiveActivity) { v.PushToken, v.StartedAt = "keep-tok", t0 }); err != nil {
		t.Fatal(err)
	}

	// Pause writes and record dev1's activity under cred-old.
	h.pause()
	if err := la.UpdateContext(context.Background(), "dev1", func(v *db.LiveActivity) {
		v.ActivityID, v.PushToken, v.StartedAt = "act-1", "tok-active", t0
	}); err != nil {
		t.Fatal(err)
	}
	h.store.mu.Lock()
	h.store.saveSeq = nil
	h.store.mu.Unlock()

	// Transfer dev1 to cred-new WITHOUT reporting a new Live Activity, forget dev-orphan, and revoke cred-old.
	h.resume()
	h.revoke("cred-old")
	h.register(db.Device{DeviceID: "dev1", Name: "Phone", APNSToken: "apns-2", Credential: "cred-new", CredentialID: "cred-new"}, prefs)
	h.forget("dev-orphan")

	la.EndCredential("cred-old")

	// 1. Transferred dev1 keeps its row and continues receiving updates.
	if r, ok := la.Row("dev1"); !ok || r.PushToken != "tok-active" {
		t.Fatalf("transferred dev1 lost row after cred-old revoke: ok=%v row=%+v", ok, r)
	}
	// 2. Orphan row is cleaned up.
	if _, hasOrphan := la.Row("dev-orphan"); hasOrphan || la.HasRowReg("dev-orphan") {
		t.Fatal("orphan row was not cleaned up by EndCredential(cred-old)")
	}
	// 3. Shared state and unrelated credential's row remain intact.
	gotLast, gotEp, gotEmpty, gotDone, gotAns := la.SharedState()
	if gotLast.Phase != wantLast.Phase || gotEp != wantEp || !gotEmpty.Equal(wantEmpty) || !gotDone.Equal(wantDone) || !gotAns.Equal(wantAns) {
		t.Fatal("EndCredential mutated shared fleet state")
	}
	if r, ok := la.Row("dev-keep"); !ok || r.PushToken != "keep-tok" {
		t.Fatalf("unrelated device row changed: ok=%v row=%+v", ok, r)
	}

	// 4. Resuming writes skips the stale cred-old save (registration fence).
	la.ResumeWrites()
	h.workers.Wait()
	h.store.mu.Lock()
	staleWrites := slices.Clone(h.store.saveSeq)
	h.store.mu.Unlock()
	if len(staleWrites) != 0 {
		t.Fatalf("stale cred-old save bypassed fence: %+v", staleWrites)
	}

	// 5. Transferred dev1 still receives live updates.
	la.Flush(assistantwire.FleetState{Phase: "working", Working: 2}, true, false)
	var sawTransferredUpdate bool
	for range 2 {
		select {
		case p := <-h.pushCh:
			if p.device == "dev1" && p.token == "tok-active" && p.event == "update" {
				sawTransferredUpdate = true
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for transferred update")
		}
	}
	if !sawTransferredUpdate {
		t.Fatal("transferred dev1 did not receive update push")
	}

	// 6. Revoking cred-new before any new LA report still ends and removes dev1's activity.
	h.revoke("cred-new")
	la.EndCredential("cred-new")
	select {
	case p := <-h.pushCh:
		if p.device != "dev1" || p.token != "tok-active" || p.event != "end" || p.priority != "10" || p.state.Phase != "" {
			t.Fatalf("cred-new revoke push = %+v, want empty end for dev1/tok-active", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cred-new revoke did not send end push for transferred device")
	}
	if _, hasRow := la.Row("dev1"); hasRow || la.HasRowReg("dev1") {
		t.Fatal("cred-new revoke left transferred dev1 row or reg")
	}

	// 7. Concurrent -race check across UpdateContext, Flush, EndCredential, PhoneLeft, HoldStart, ResumeWrites.
	var wg sync.WaitGroup
	var stop atomic.Bool
	for i := range 3 {
		cred := "race-cred"
		devID := "race-dev"
		if i == 1 {
			cred = "race-cred-2"
			devID = "race-dev-2"
		}
		h.register(db.Device{DeviceID: devID, Name: devID, APNSToken: "apns", Credential: cred, CredentialID: cred}, prefs)
	}
	wg.Add(4)
	go func() {
		defer wg.Done()
		for range 20 {
			_ = la.UpdateContext(context.Background(), "race-dev", func(v *db.LiveActivity) {
				v.PushToken, v.StartedAt = "rtok", h.now()
			})
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			la.Flush(assistantwire.FleetState{Phase: "working", Working: 1}, true, false)
			la.PhoneLeft("race-dev", true)
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			la.HoldStart(context.Background(), "race-dev", h.now(), app.FleetMaxAge)
			la.ResumeWrites()
		}
	}()
	go func() {
		defer wg.Done()
		for !stop.Load() {
			la.EndCredential("race-cred-2")
			h.register(db.Device{DeviceID: "race-dev-2", Name: "race-dev-2", APNSToken: "apns", Credential: "race-cred-2", CredentialID: "race-cred-2"}, prefs)
			break
		}
	}()
	wg.Wait()
	stop.Store(true)
	h.workers.Wait()
}

func TestLiveActivitiesPhoneLeftAndWidgets(t *testing.T) {
	h := newFakeLAHost(t)
	prefs := app.LiveActivityPrefs{LiveActivity: true, IslandLeft: app.IslandSlotStatus, IslandRight: app.IslandSlotStatus}
	h.register(db.Device{DeviceID: "phone", Name: "Phone", APNSToken: "apns-1", Credential: "c1", CredentialID: "c1"}, prefs)
	la := h.newRuntime()
	t0 := h.now()
	la.Update("phone", func(v *db.LiveActivity) {
		v.ActivityID, v.PushToken, v.StartedAt = "act-1", "tok-1", t0
	})

	working := assistantwire.FleetState{Phase: "working", Working: 1}
	la.Broadcast(working)
	h.advance(2 * time.Minute)
	la.PhoneLeft("phone", true)
	if la.RepairPending() {
		t.Fatal("clean PhoneLeft within FleetOpenFresh armed repair")
	}

	// IntakeChanged wakes widgetChanges without waking LiveActivity signal.
	select {
	case <-la.Signal():
	default:
	}
	rev := la.IntakeChanged()
	if rev != 1 || la.IntakeRevision() != 1 {
		t.Fatalf("IntakeChanged = %d, rev = %d", rev, la.IntakeRevision())
	}
	select {
	case <-la.WidgetChanges():
	default:
		t.Fatal("IntakeChanged did not signal WidgetChanges")
	}
	select {
	case <-la.Signal():
		t.Fatal("IntakeChanged unexpectedly signaled LiveActivity loop")
	default:
	}

	// Phone left before IntakeSent(rev): widgets still need a wake after WidgetGap.
	la.PhoneLeft("phone", true)
	h.advance(app.WidgetGap)
	la.WakeWidgets(la.ShownState())
	h.mu.Lock()
	wakeCount := len(h.wakes)
	h.mu.Unlock()
	if wakeCount != 1 {
		t.Fatalf("widget wakes = %d, want 1", wakeCount)
	}

	// Confirming IntakeSent(rev) before PhoneLeft suppresses duplicate wake after WidgetGap.
	rev2 := la.IntakeChanged()
	la.IntakeSent(rev2)
	if la.ShownIntake() != rev2 {
		t.Fatalf("ShownIntake = %d, want %d", la.ShownIntake(), rev2)
	}
	la.PhoneLeft("phone", true)
	h.advance(app.WidgetGap)
	la.WakeWidgets(la.ShownState())
	h.mu.Lock()
	wakeCount = len(h.wakes)
	h.mu.Unlock()
	if wakeCount != 1 {
		t.Fatalf("widget wakes after IntakeSent = %d, want 1", wakeCount)
	}
}

func TestLiveActivitiesEndCredentialClearsDeliveryMapsAndPreservesTimers(t *testing.T) {
	h := newFakeLAHost(t)
	prefs := app.LiveActivityPrefs{LiveActivity: true, IslandLeft: app.IslandSlotStatus, IslandRight: app.IslandSlotStatus}
	la := h.newRuntime()
	t0 := h.now()
	emptyAt, doneSince, answeredAt := t0, t0.Add(time.Second), t0.Add(2*time.Second)
	state := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 1}
	la.SeedSharedStateForTest(state, 3, emptyAt, doneSince, answeredAt)
	for _, id := range []string{"phone", "tablet", "idle", "unreachable", "other"} {
		cred := "dev_revoked"
		if id == "other" {
			cred = "dev_other"
		}
		h.register(db.Device{DeviceID: id, Name: id, APNSToken: id + "-apns", Credential: cred, CredentialID: cred}, prefs)
		la.Update(id, func(v *db.LiveActivity) {
			v.PushToStartToken, v.StartedAt = id+"-start", t0
			if id != "idle" {
				v.ActivityID, v.PushToken = id+"-act", id+"-tok"
			}
		})
		la.SeedDeviceDeliveryForTest(id, []byte("previous state"), t0, 3)
	}
	if rowsN, sentN, sentAtN, startedN := la.DeliveryCounts(); rowsN != 5 || sentN != 5 || sentAtN != 5 || startedN != 5 ||
		la.SentCount() != 5 || la.SentAtCount() != 5 || la.StartedCount() != 5 {
		t.Fatalf("unexpected pre-revocation counts: %d/%d/%d/%d", rowsN, sentN, sentAtN, startedN)
	}
	wantOther, ok := la.Row("other")
	if !ok {
		t.Fatal("missing seeded other row")
	}

	h.revoke("dev_revoked")
	la.EndCredential("dev_revoked")

	gotLast, gotEp, gotEmpty, gotDone, gotAns := la.SharedState()
	if gotLast.Phase != state.Phase || gotLast.NeedsYou != state.NeedsYou || gotEp != 3 ||
		gotEmpty.IsZero() || !gotEmpty.Equal(emptyAt) ||
		gotDone.IsZero() || !gotDone.Equal(doneSince) ||
		gotAns.IsZero() || !gotAns.Equal(answeredAt) {
		t.Fatalf("shared state mutated: last=%+v ep=%d empty=%v done=%v ans=%v", gotLast, gotEp, gotEmpty, gotDone, gotAns)
	}
	if rowsN, sentN, sentAtN, startedN := la.DeliveryCounts(); rowsN != 1 || sentN != 1 || sentAtN != 1 || startedN != 1 ||
		la.SentCount() != 1 || la.SentAtCount() != 1 || la.StartedCount() != 1 {
		t.Fatalf("revoked device delivery maps not cleared: %d/%d/%d/%d", rowsN, sentN, sentAtN, startedN)
	}
	if gotOther, ok := la.Row("other"); !ok || gotOther != wantOther {
		t.Fatalf("other row changed: ok=%v got=%+v want=%+v", ok, gotOther, wantOther)
	}
	if sent, sentAt, ok := la.SentState("other"); !ok || string(sent) != "previous state" || !sentAt.Equal(t0) {
		t.Fatalf("other sent state changed: ok=%v sent=%q at=%v", ok, string(sent), sentAt)
	}
	if ep, ok := la.StartedEpisode("other"); !ok || ep != 3 {
		t.Fatalf("other started episode changed: ok=%v ep=%d", ok, ep)
	}
	for _, id := range []string{"phone", "tablet", "idle", "unreachable"} {
		if _, ok := la.Row(id); ok {
			t.Fatalf("revoked device %s still has row", id)
		}
		if sent, _, ok := la.SentState(id); ok || len(sent) != 0 {
			t.Fatalf("revoked device %s still has sent state: ok=%v sent=%q", id, ok, string(sent))
		}
		if _, ok := la.StartedEpisode(id); ok {
			t.Fatalf("revoked device %s still has started episode", id)
		}
	}
}
