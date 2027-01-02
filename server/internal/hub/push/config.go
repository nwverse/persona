package push

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Store is the device rows and hub settings the pusher persists. The hub's database satisfies it.
type Store interface {
	UpsertDevice(ctx context.Context, d db.Device) error
	Devices(ctx context.Context) ([]db.Device, error)
	DeleteDevice(ctx context.Context, id string) error
	DeleteDeviceIfCurrent(ctx context.Context, expected db.Device) (bool, error)
	ReconcilePushDevices(ctx context.Context, at time.Time, maxIdle time.Duration) ([]db.PushDeviceRetirement, error)
	SetDevicePrefs(ctx context.Context, id, credential string, prefs json.RawMessage) error
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// Config is what a Pusher is made with: where it persists, and the facts of the hub it reads. The Pusher keeps its own
// copy, so nothing outside changes a push decision once it runs. Every func may be nil. It is an alias to an
// unexported struct so this package adds no exported-field record.
type Config = config

type config struct {
	Store Store
	// WebStore keeps the browsers' subscriptions and the VAPID key (nil: in memory).
	WebStore pushapp.WebPushStore
	// CardStore keeps where each card's alerts went (nil: not kept).
	CardStore pushapp.CardStore
	Logf      func(string, ...any)
	// APNs is the hub's own key (OwnAPNs); nil: every push goes through the relay its phone registered with.
	APNs *apns.Client
	// Relay posts to the relays the phones registered with (RelayClient).
	Relay *http.Client
	// Now and Sleep are the clock: Sleep waits between two tries of a push (nil: the wall clock's).
	Now   func() time.Time
	Sleep func(time.Duration)

	// Gate admits a write under the hub's snapshot pause; HeldContext marks a context already admitted through it.
	Gate        pushapp.WriteGate
	HeldContext func(context.Context) context.Context
	// Life ends with the hub; Workers counts the background work it waits for before its database closes.
	Life    context.Context
	Workers *sync.WaitGroup

	// The hub's facts; the Pusher's fields of the same names say what each is.
	PrivateOnly   bool
	HubID         func() string
	UserLang      func() i18n.Lang
	UserLoc       func() *time.Location
	Attention     func() *assistantwire.Attention
	DesktopOnline func() bool
	DesktopOpen   func(device string) bool
	Revoked       func(credential string) bool
	DRQuarantined func() bool

	// What the hub does when something changed here.
	DevicesChanged   func()
	AssistantUpdated func()
	OnZeroAccepted   func(manager string, ev assistantwire.PushDeliveryFailed)
	Traffic          func(TrafficEvent)
	// Identity hashes an id for traffic accounting and logs.
	Identity func(string) string
}

// RelayClient is the client the pushes to the phones' relays share: it keeps its connections.
func RelayClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second, Transport: apns.NewTransport()}
}

// OwnAPNs loads the hub's own APNs key from dir/apns.json; nil when there is none that can be used.
func OwnAPNs(dir string, logf func(string, ...any)) *apns.Client {
	b, err := os.ReadFile(filepath.Join(dir, "apns.json"))
	if err != nil {
		logf("push: no %s, pushing through each phone's relay (docs/operations/push-relay.md)", filepath.Join(dir, "apns.json"))
		return nil
	}
	var cfg apnsConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		logf("push: apns.json: %v; pushing through the relay", err)
		return nil
	}
	c, err := apns.New(cfg)
	if err != nil {
		logf("push: apns key: %v; pushing through the relay", err)
		return nil
	}
	logf("push enabled (key %s, topic %s)", cfg.KeyID, cfg.Topic)
	return c
}

func (c config) pusher() *Pusher {
	p := &Pusher{
		store: c.Store, direct: c.APNs, logf: c.Logf, now: c.Now, gate: c.Gate, heldContext: c.HeldContext, life: c.Life, workers: c.Workers,
		privateOnly: c.PrivateOnly, hubID: c.HubID, userLang: c.UserLang, userLoc: c.UserLoc, attention: c.Attention,
		desktopOnline: c.DesktopOnline, desktopOpen: c.DesktopOpen, revoked: c.Revoked, drQuarantined: c.DRQuarantined,
		devicesChanged: c.DevicesChanged, assistantUpdated: c.AssistantUpdated, onZeroAccepted: c.OnZeroAccepted,
		traffic: c.Traffic, identity: c.Identity,
		devices: map[string]Device{}, replaced: map[string]string{}, failed: map[string]pushFailure{}, withdrawals: newWithdrawals(),
		relay:       c.Relay,
		unifiedPush: NewUnifiedPushClient(),
		retryWaits:  slices.Clone(defaultRetryWaits), p0RetryBudget: defaultP0RetryBudget, sleep: c.Sleep, storeTimeout: DeviceStoreTimeout,
	}
	if p.logf == nil {
		p.logf = func(string, ...any) {}
	}
	if p.now == nil {
		p.now = time.Now
	}
	if p.workers == nil {
		p.workers = new(sync.WaitGroup)
	}
	p.cardWrites = pushapp.NewCardWriter(c.CardStore, c.Gate, p.logf)
	p.web = pushapp.NewWebPusher(pushapp.WebPusherConfig{
		Store:         func() pushapp.WebPushStore { return c.WebStore },
		WriteGate:     func() pushapp.WriteGate { return c.Gate },
		Logf:          p.logf,
		IsRevoked:     p.IsRevoked,
		DRQuarantined: c.DRQuarantined,
		StoreTimeout:  DeviceStoreTimeout,
	})
	return p
}

// held marks ctx as already admitted through the write gate.
func (p *Pusher) held(ctx context.Context) context.Context {
	if p.heldContext == nil {
		return ctx
	}
	return p.heldContext(ctx)
}

// identityOf is id as traffic accounting and logs name it.
func (p *Pusher) identityOf(id string) string {
	if p.identity == nil {
		return ""
	}
	return p.identity(id)
}

func (p *Pusher) gradingChanged() {
	if p.assistantUpdated != nil {
		p.assistantUpdated()
	}
}

// CloseCardWrites writes the card delivery attempts still queued.
func (p *Pusher) CloseCardWrites(ctx context.Context) error {
	if p == nil || p.cardWrites == nil {
		return nil
	}
	return p.cardWrites.Close(ctx)
}
