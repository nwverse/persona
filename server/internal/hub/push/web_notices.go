package push

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/relayproto"
	"github.com/nwverse/persona/server/internal/webpush"
)

// Web Push (#7459, docs/web/web.md "Web Push"): a browser that turned it on in Settings › Notifications gets what a phone
// would be pushed (cards, finished turns, reminders, decisions, notify API alerts) while no Persona page of it is open.
// Open, the page notifies by itself (web lib/attention-signals.ts), so nothing shows twice.
// The payload is encrypted to the browser (RFC 8291): its vendor's push service sees ciphertext only.
//
// The stateful delivery runtime (VAPID key cache/persistence, subscription table, delivery status, epoch fencing,
// deferred forgets, and per-subscription FIFO queues) lives in server/internal/hub/push/app.WebPusher. This file decides
// which browsers a notice goes to and what it says there; the hub says which have a page open.

// AwayFor is how long an alert for a device that is away stays news: what the hub's notify ring and a browser's push
// service keep it. Later, its card is in the lists.
const AwayFor = 30 * time.Minute

// OpenPages are the devices with a connection now: by the device id their client_hello named, else by credential (a
// page from before it named one).
type OpenPages map[string]bool

// pageKey keys a page by its device id, or by its credential apart from device ids.
func pageKey(device, credential string) string {
	if device != "" {
		return device
	}
	return "credential\x00" + credential
}

// Add records a page of device, or of credential when it named no device.
func (o OpenPages) Add(device, credential string) {
	if device != "" || credential != "" {
		o[pageKey(device, credential)] = true
	}
}

// Has reports whether the browser subscribed as s has a page open.
func (o OpenPages) Has(s Subscription) bool {
	return o[s.Device] || s.Credential != "" && o[pageKey("", s.Credential)]
}

// NotifyBrowsers hands n to every subscribed browser with no page open now that has the features n requires, that only
// picks (nil: all) and whose settings take it (choice, the decision a socket gets). open is asked only when a browser is
// subscribed. The caller may hold its own locks: what is sent goes in the background.
func (p *Pusher) NotifyBrowsers(n LiveNotice, choice func(device, credential string) (ok, quiet bool), only func(credential string) bool, open func() OpenPages) Reach {
	var out Reach
	w := p.WebPusher()
	browsers := w.List()
	if len(browsers) == 0 {
		return out
	}
	pages := open()
	msgIn, _ := pushburst.Messages(n.Kind, n.Build)
	for _, s := range browsers {
		if pages.Has(s) || only != nil && !only(s.Credential) || !webSubHasFeatures(s.Features, n.Features) || n.Without.Is(s.Device, s.Credential) {
			continue
		}
		out.Reachable++
		ok, quiet := choice(s.Device, s.Credential)
		if !ok {
			continue
		}
		msg := pushburst.WebMessage(n.Kind, msgIn(p.webPushLang(s)), quiet)
		plain, err := pushburst.FitWebMessage(msg)
		if err != nil {
			p.logf("web push %s: %v", cmp.Or(s.Browser, s.Device), err)
			continue
		}
		if !w.DispatchCard(n.Log, s, plain, webpush.Message{TTL: AwayFor, Urgency: webPushUrgency(n.Kind), Topic: webpush.TopicFor(pushburst.WebTag(msg))}) {
			continue
		}
		out.Selected++
		out.Delivered = true
	}
	return out
}

func webSubHasFeatures(features, required []string) bool {
	return !slices.ContainsFunc(required, func(f string) bool {
		return f != "" && !slices.Contains(features, f)
	})
}

// webPushLang is the language s's pushes are written in: the one it subscribed in, else the user's.
func (p *Pusher) webPushLang(s Subscription) i18n.Lang {
	if l := i18n.Lang(s.Locale); i18n.Valid(l) {
		return l
	}
	return p.ownerLang()
}

// ownerLang is the user's language.
func (p *Pusher) ownerLang() i18n.Lang {
	if p != nil && p.userLang != nil {
		return p.userLang()
	}
	return i18n.Default
}

// webPushUrgency: something waiting on the user goes at once, even to a browser saving battery.
func webPushUrgency(kind string) string {
	switch kind {
	case "interaction", "reply", "assistant", "call":
		return webpush.UrgencyHigh
	}
	return webpush.UrgencyNormal
}

// RingBrowsers pushes an urgent call to each subscribed browser that rings for calls and has no page open, and answers
// how many that is (docs/assistant/urgent-call.md "Who rings").
func (p *Pusher) RingBrowsers(call assistantwire.CallRing, open OpenPages) int {
	rang := 0
	w := p.WebPusher()
	for _, s := range w.List() {
		if open.Has(s) || !slices.Contains(s.Features, urgentCallRingFeature) {
			continue
		}
		plain, err := pushburst.FitWebMessage(callPushMessage(call, p.webPushLang(s)))
		if err != nil {
			p.logf("urgent call %s: web push %s: %v", call.ID, cmp.Or(s.Browser, s.Device), err)
			continue
		}
		w.Dispatch(s, plain, webpush.Message{TTL: time.Duration(relayproto.ClampVoIPTTL(call.TTL)) * time.Second, Urgency: webpush.UrgencyHigh, Topic: webpush.TopicFor(pushburst.WebTag(map[string]any{"kind": "call", "id": call.ID.String()}))})
		rang++
	}
	return rang
}

// callPushMessage is what the service worker is given for a ring (web lib/sw-push.ts): kind call, the call's id and
// conversation, a title by what the call is about and the matter's few words, in the browser's language.
func callPushMessage(call assistantwire.CallRing, l i18n.Lang) map[string]any {
	title := i18n.T(l, "hub-webpush.call_urgent")
	kind := string(cmp.Or(call.Kind, assistantwire.UrgentCallKindUrgent))
	if call.Kind == assistantwire.UrgentCallKindReview {
		title = i18n.T(l, "hub-webpush.call_review")
	}
	return map[string]any{"v": 1, "kind": "call", "id": call.ID.String(), "call_kind": kind, "conversation_id": string(call.ConversationID),
		"attempt": call.Attempt, "title": title, "body": call.Title, "link": "/persona/" + string(call.ConversationID)}
}

// webStatusOf is device's subscription now.
func (p *Pusher) webStatusOf(device string) Status {
	w := p.WebPusher()
	s, ok := w.Get(device)
	if !ok {
		return Status{}
	}
	host := ""
	if u, err := url.Parse(s.Endpoint); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	created, updated := s.CreatedAt, s.UpdatedAt
	return Status{Subscribed: true, Service: webpush.Service(host), Host: host, Browser: s.Browser,
		Current: s.Key != "" && s.Key == w.CurrentKey(), Endpoint: s.Endpoint, CreatedAt: &created, UpdatedAt: &updated,
		Delivery: w.Delivery(device)}
}

// webListed is every subscribed browser, renewed last first.
func (p *Pusher) webListed() []Listed {
	out := []Listed{}
	for _, s := range p.WebPusher().List() {
		st := p.webStatusOf(s.Device)
		out = append(out, Listed{Device: s.Device, Browser: s.Browser, Service: st.Service, Current: st.Current, UpdatedAt: s.UpdatedAt, Delivery: st.Delivery})
	}
	slices.SortFunc(out, func(a, b Listed) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return out
}

// WebRoutes binds a browser's Web Push API to p's subscriptions. credential is what a request subscribes as ("" for the
// hub's own or a pairing token).
func (p *Pusher) WebRoutes(credential func(*http.Request) string) WebDeps {
	w := p.WebPusher()
	return WebDeps{
		Logf:       p.logf,
		Available:  func() bool { return w != nil },
		Credential: credential,
		UserLang:   p.ownerLang,
		Status:     p.webStatusOf,
		Get:        w.Get,
		Key: func(ctx context.Context) (string, error) {
			key, err := w.Key(ctx)
			return key.Public, err
		},
		CheckEndpoint:       w.CheckEndpoint,
		Subscribe:           w.Subscribe,
		Unsubscribe:         w.Unsubscribe,
		Push:                w.Push,
		TestTimeout:         w.TestTimeout,
		IsCredentialRevoked: func(err error) bool { return errors.Is(err, pushapp.ErrCredentialRevoked) },
		IsOwned:             func(err error) bool { return errors.Is(err, pushapp.ErrWebPushOwned) },
	}
}
