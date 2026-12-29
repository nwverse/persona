package hub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// XR headset presence and three-surface alert arbitration, plus the voice-source L2 safety gate.
//
// The headset reports wearing state every 15 seconds (wearing_state). Presence expires after 45 seconds
// (ttl_ms is capped at that), and off_head / unknown / disconnect invalidates it immediately. When a
// headset is wearing, can present and alive, a new interaction card is offered to it first:
//
//   - The card goes to the headset socket only. Phone pushes, phone notify sockets, offline rings and web
//     push are held for up to 2 seconds waiting for the headset's first-frame display receipt
//     (interaction_seen with engagement "shown").
//   - If the receipt arrives in time, the lease is held for 15 seconds and Mac desktop clients get
//     alert_lease{phase:"held", mute_mac_banner:true} so they keep the list but mute banners. An
//     "engaged" receipt (user expanded the card) extends the hold to at most 60 seconds total.
//   - If 2 seconds pass without a receipt, the 15-second hold expires, the headset reports off_head/unknown,
//     expires, or disconnects, the lease is released and the normal phone push and Mac banner are sent at
//     once. A card with less than 60 seconds left before expiry rings on both headset and phone immediately.
//   - When the interaction resolves, the lease ends without ringing the phone.
//
// Everything is additive and opt-in: a headset declares feature xr_presence_v1 and
// device_form_factor "xr" in client_hello. Without such a connected, wearing headset the existing push path
// runs unchanged.
const (
	featureXRPresence   = "xr_presence_v1"
	xrDeviceFormFactor  = "xr"
	xrPresenceTTL       = 45 * time.Second
	xrHeartbeatInterval = 15 * time.Second // the client's reporting cadence; the hub enforces ttl_ms
	xrShownWait         = 2 * time.Second
	xrHoldFor           = 15 * time.Second
	xrHoldMax           = 60 * time.Second
	xrExpiringGuard     = 60 * time.Second

	xrStateOnHead  = "on_head"
	xrStateOffHead = "off_head"
	xrStateUnknown = "unknown"

	xrEngagementShown    = "shown"
	xrEngagementEngaged  = "engaged"
	xrEngagementDeferred = "deferred"

	xrLeasePending  = "pending"
	xrLeaseHeld     = "held"
	xrLeaseReleased = "released"
	xrLeaseEnded    = "ended"

	codeVoiceGestureRequired = "voice_gesture_required"
)

var errVoiceGestureRequired = errors.New("L2 high-risk actions need a pinch or gesture confirmation on screen; voice input cannot approve or send them")

// xrPresenceState is the hub's XR presence and alert-lease state. The zero value is ready to use; maps are
// allocated lazily. Its own mutex never nests with Hub.mu: broadcast and delivery run after releasing it.
type xrPresenceState struct {
	mu       sync.Mutex
	headsets map[string]*xrHeadset
	leases   map[string]*xrAlertLease
	// now and the durations are test hooks; zero values use the production defaults.
	now         func() time.Time
	shownWait   time.Duration
	holdFor     time.Duration
	holdMax     time.Duration
	presenceTTL time.Duration
}

type xrHeadset struct {
	key         string
	client      *client
	state       string
	canPresent  bool
	seq         int64
	hasSeq      bool
	updatedAt   time.Time
	expiresAt   time.Time
	ttl         time.Duration
	expiryTimer *time.Timer
}

type xrAlertLease struct {
	key          string
	id           string
	createdAt    time.Time
	headsetKey   string
	headset      *client
	phase        string
	startedAt    time.Time
	shownAt      time.Time
	until        time.Time
	expiresAt    time.Time
	timer        *time.Timer
	gen          uint64
	deliverPhone func(*client)
}

// xrWearingState is the upstream wearing_state frame.
type xrWearingState struct {
	State      string `json:"state"`
	CanPresent bool   `json:"can_present"`
	Seq        int64  `json:"seq"`
	TTLMS      int64  `json:"ttl_ms"`
	Source     string `json:"source"`
}

func (h *Hub) xrNow() time.Time {
	if h.xr.now != nil {
		return h.xr.now()
	}
	return time.Now()
}

func (h *Hub) xrShownWait() time.Duration {
	if h.xr.shownWait > 0 {
		return h.xr.shownWait
	}
	return xrShownWait
}

func (h *Hub) xrHoldFor() time.Duration {
	if h.xr.holdFor > 0 {
		return h.xr.holdFor
	}
	return xrHoldFor
}

func (h *Hub) xrHoldMax() time.Duration {
	if h.xr.holdMax > 0 {
		return h.xr.holdMax
	}
	return xrHoldMax
}

func (h *Hub) xrPresenceTTL() time.Duration {
	if h.xr.presenceTTL > 0 {
		return h.xr.presenceTTL
	}
	return xrPresenceTTL
}

func xrClientKey(c *client) string {
	if c == nil {
		return ""
	}
	if c.device != "" {
		return c.device
	}
	return fmt.Sprintf("client:%p", c)
}

func xrLeaseKey(id string, createdAt time.Time) string {
	return id + "\x00" + createdAt.UTC().Format(time.RFC3339Nano)
}

// declaresXR reports whether the client declared feature xr_presence_v1 in client_hello.
func (c *client) declaresXR() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.meta.features[featureXRPresence]
}

// isXRHeadset reports whether the client is an XR headset that opted into presence arbitration.
func (c *client) isXRHeadset() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.meta.features[featureXRPresence] && strings.EqualFold(strings.TrimSpace(c.meta.DeviceFormFactor), xrDeviceFormFactor)
}

func (h *Hub) onXRWearingState(c *client, st xrWearingState) {
	if c == nil || !c.isXRHeadset() {
		return
	}
	state := strings.ToLower(strings.TrimSpace(st.State))
	switch state {
	case xrStateOnHead, xrStateOffHead, xrStateUnknown:
	default:
		state = xrStateUnknown
	}
	ttl := h.xrPresenceTTL()
	if st.TTLMS > 0 {
		reported := time.Duration(st.TTLMS) * time.Millisecond
		if reported < ttl {
			ttl = reported
		}
	}
	if ttl <= 0 {
		ttl = xrPresenceTTL
	}
	now := h.xrNow()
	key := xrClientKey(c)
	var releases []*xrAlertLease
	h.xr.mu.Lock()
	if h.xr.headsets == nil {
		h.xr.headsets = map[string]*xrHeadset{}
	}
	hs := h.xr.headsets[key]
	if hs == nil || hs.client != c {
		hs = &xrHeadset{key: key, client: c}
		h.xr.headsets[key] = hs
	}
	if st.Seq > 0 {
		if hs.hasSeq && st.Seq <= hs.seq {
			h.xr.mu.Unlock()
			return // out of order: the newer heartbeat already won
		}
		hs.seq, hs.hasSeq = st.Seq, true
	}
	if hs.expiryTimer != nil {
		hs.expiryTimer.Stop()
		hs.expiryTimer = nil
	}
	hs.state, hs.canPresent, hs.updatedAt, hs.ttl = state, st.CanPresent, now, ttl
	if state != xrStateOnHead || !st.CanPresent {
		hs.expiresAt = now
		releases = h.xrReleaseHeadsetLeasesLocked(key)
		h.xr.mu.Unlock()
		h.xrDeliverReleases(releases)
		return
	}
	hs.expiresAt = now.Add(ttl)
	expiresAt := hs.expiresAt
	hs.expiryTimer = time.AfterFunc(ttl, func() { h.xrHeadsetExpired(key, hs, expiresAt) })
	h.xr.mu.Unlock()
}

func (h *Hub) xrHeadsetExpired(key string, hs *xrHeadset, expiresAt time.Time) {
	h.xr.mu.Lock()
	if h.xr.headsets[key] != hs || !hs.expiresAt.Equal(expiresAt) {
		h.xr.mu.Unlock()
		return
	}
	hs.state, hs.expiresAt, hs.expiryTimer = xrStateUnknown, h.xrNow(), nil
	releases := h.xrReleaseHeadsetLeasesLocked(key)
	h.xr.mu.Unlock()
	h.xrDeliverReleases(releases)
}

func (h *Hub) xrActiveHeadsetLocked(now time.Time) *xrHeadset {
	var best *xrHeadset
	for _, hs := range h.xr.headsets {
		if hs == nil || hs.client == nil || hs.state != xrStateOnHead || !hs.canPresent || !now.Before(hs.expiresAt) {
			continue
		}
		if best == nil || hs.updatedAt.After(best.updatedAt) {
			best = hs
		}
	}
	return best
}

// xrReleaseHeadsetLeasesLocked removes every pending/held lease for headset key and returns them for
// escalation. h.xr.mu is held.
func (h *Hub) xrReleaseHeadsetLeasesLocked(key string) []*xrAlertLease {
	var out []*xrAlertLease
	for k, lease := range h.xr.leases {
		if lease.headsetKey != key || lease.phase != xrLeasePending && lease.phase != xrLeaseHeld {
			continue
		}
		if lease.timer != nil {
			lease.timer.Stop()
			lease.timer = nil
		}
		lease.phase = xrLeaseReleased
		delete(h.xr.leases, k)
		out = append(out, lease)
	}
	return out
}

func (h *Hub) xrDeliverReleases(releases []*xrAlertLease) {
	for _, lease := range releases {
		h.xrBroadcastLease(lease, xrLeaseReleased, time.Time{}, false)
		if lease.deliverPhone != nil {
			lease.deliverPhone(lease.headset)
		}
	}
}

// xrBeginLease offers a card to the active headset first. deliverHeadset returns whether the headset
// socket took the frame; deliverPhone performs the normal phone/Mac delivery when the lease is released.
// It returns false when arbitration does not apply, so the caller runs the normal path unchanged.
func (h *Hub) xrBeginLease(id string, createdAt, expiresAt time.Time, deliverHeadset func(*client) bool, deliverPhone func(*client)) bool {
	if id == "" {
		return false
	}
	now := h.xrNow()
	h.xr.mu.Lock()
	hs := h.xrActiveHeadsetLocked(now)
	if hs == nil || hs.client == nil {
		h.xr.mu.Unlock()
		return false
	}
	if !expiresAt.IsZero() && expiresAt.Sub(now) < xrExpiringGuard {
		h.xr.mu.Unlock()
		return false // expiring within 60s: headset and phone ring together
	}
	key := xrLeaseKey(id, createdAt)
	if cur := h.xr.leases[key]; cur != nil && (cur.phase == xrLeasePending || cur.phase == xrLeaseHeld) {
		h.xr.mu.Unlock()
		return false
	}
	if h.xr.leases == nil {
		h.xr.leases = map[string]*xrAlertLease{}
	}
	lease := &xrAlertLease{key: key, id: id, createdAt: createdAt, headsetKey: hs.key, headset: hs.client,
		phase: xrLeasePending, startedAt: now, expiresAt: expiresAt, deliverPhone: deliverPhone}
	h.xr.leases[key] = lease
	lease.gen++
	gen := lease.gen
	lease.timer = time.AfterFunc(h.xrShownWait(), func() { h.xrLeaseTimeout(lease, xrLeasePending, gen) })
	h.xr.mu.Unlock()
	if !deliverHeadset(hs.client) {
		h.xr.mu.Lock()
		if h.xr.leases[key] == lease {
			delete(h.xr.leases, key)
			if lease.timer != nil {
				lease.timer.Stop()
				lease.timer = nil
			}
		}
		h.xr.mu.Unlock()
		return false
	}
	return true
}

func (h *Hub) xrLeaseTimeout(lease *xrAlertLease, phase string, gen uint64) {
	h.xr.mu.Lock()
	cur := h.xr.leases[lease.key]
	if cur != lease || cur.phase != phase || cur.gen != gen {
		h.xr.mu.Unlock()
		return
	}
	delete(h.xr.leases, lease.key)
	lease.phase = xrLeaseReleased
	lease.timer = nil
	deliver := lease.deliverPhone
	hs := lease.headset
	h.xr.mu.Unlock()
	h.xrBroadcastLease(lease, xrLeaseReleased, time.Time{}, false)
	if deliver != nil {
		deliver(hs)
	}
}

func (h *Hub) xrFindLeaseLocked(id string, createdAt time.Time, c *client) *xrAlertLease {
	key := xrClientKey(c)
	if !createdAt.IsZero() {
		if lease := h.xr.leases[xrLeaseKey(id, createdAt)]; lease != nil && lease.headsetKey == key {
			return lease
		}
	}
	var best *xrAlertLease
	for _, lease := range h.xr.leases {
		if lease.id != id || lease.headsetKey != key {
			continue
		}
		if lease.phase != xrLeasePending && lease.phase != xrLeaseHeld {
			continue
		}
		if !createdAt.IsZero() && !lease.createdAt.Equal(createdAt) {
			continue
		}
		if best == nil || lease.startedAt.After(best.startedAt) {
			best = lease
		}
	}
	return best
}

// xrOnInteractionSeen handles the headset's display/engagement receipt (interaction_seen). It is a no-op
// for any client without a pending or held lease.
func (h *Hub) xrOnInteractionSeen(c *client, id string, createdAt time.Time, surface, engagement string) {
	if id == "" || c == nil || !c.isXRHeadset() {
		return
	}
	engagement = strings.ToLower(strings.TrimSpace(engagement))
	now := h.xrNow()
	h.xr.mu.Lock()
	lease := h.xrFindLeaseLocked(id, createdAt, c)
	if lease == nil {
		h.xr.mu.Unlock()
		return
	}
	switch engagement {
	case "", xrEngagementShown, xrEngagementEngaged:
		if lease.phase == xrLeasePending && engagement == xrEngagementShown && now.Sub(lease.startedAt) > h.xrShownWait() {
			// The receipt missed the 2s window; release now instead of waiting for a late timer.
			if lease.timer != nil {
				lease.timer.Stop()
				lease.timer = nil
			}
			delete(h.xr.leases, lease.key)
			lease.phase = xrLeaseReleased
			deliver, hs := lease.deliverPhone, lease.headset
			h.xr.mu.Unlock()
			h.xrBroadcastLease(lease, xrLeaseReleased, time.Time{}, false)
			if deliver != nil {
				deliver(hs)
			}
			return
		}
		if lease.phase == xrLeasePending {
			lease.phase = xrLeaseHeld
			lease.shownAt = now
		}
		if lease.phase != xrLeaseHeld {
			h.xr.mu.Unlock()
			return
		}
		until := now.Add(h.xrHoldFor())
		if engagement == xrEngagementEngaged {
			until = lease.startedAt.Add(h.xrHoldMax())
		}
		if max := lease.startedAt.Add(h.xrHoldMax()); until.After(max) {
			until = max
		}
		if !lease.expiresAt.IsZero() && until.After(lease.expiresAt) {
			until = lease.expiresAt
		}
		if !until.After(now) {
			until = now
		}
		lease.until = until
		if lease.timer != nil {
			lease.timer.Stop()
			lease.timer = nil
		}
		lease.gen++
		gen := lease.gen
		lease.timer = time.AfterFunc(until.Sub(now), func() { h.xrLeaseTimeout(lease, xrLeaseHeld, gen) })
		h.xr.mu.Unlock()
		h.xrBroadcastLease(lease, xrLeaseHeld, until, true)
	case xrEngagementDeferred:
		if lease.phase != xrLeasePending && lease.phase != xrLeaseHeld {
			h.xr.mu.Unlock()
			return
		}
		if lease.timer != nil {
			lease.timer.Stop()
			lease.timer = nil
		}
		lease.phase = xrLeaseEnded
		delete(h.xr.leases, lease.key)
		h.xr.mu.Unlock()
		h.xrBroadcastLease(lease, xrLeaseEnded, time.Time{}, false)
	}
	_ = surface
}

// xrEndLease ends the pending/held lease for a resolved or withdrawn interaction without ringing the phone.
func (h *Hub) xrEndLease(id string, createdAt time.Time) {
	if id == "" {
		return
	}
	h.xr.mu.Lock()
	var ended []*xrAlertLease
	for k, lease := range h.xr.leases {
		if lease.id != id || lease.phase != xrLeasePending && lease.phase != xrLeaseHeld {
			continue
		}
		if !createdAt.IsZero() && !lease.createdAt.IsZero() && !lease.createdAt.Equal(createdAt) {
			continue
		}
		if lease.timer != nil {
			lease.timer.Stop()
			lease.timer = nil
		}
		lease.phase = xrLeaseEnded
		delete(h.xr.leases, k)
		ended = append(ended, lease)
	}
	h.xr.mu.Unlock()
	for _, lease := range ended {
		h.xrBroadcastLease(lease, xrLeaseEnded, time.Time{}, false)
	}
}

// xrClientGone drops a headset's presence and releases its leases when its socket closes.
func (h *Hub) xrClientGone(c *client) {
	if c == nil {
		return
	}
	key := xrClientKey(c)
	h.xr.mu.Lock()
	if hs := h.xr.headsets[key]; hs != nil && hs.client == c {
		if hs.expiryTimer != nil {
			hs.expiryTimer.Stop()
			hs.expiryTimer = nil
		}
		delete(h.xr.headsets, key)
	}
	var releases []*xrAlertLease
	for k, lease := range h.xr.leases {
		if lease.headset != c && lease.headsetKey != key {
			continue
		}
		if lease.phase != xrLeasePending && lease.phase != xrLeaseHeld {
			continue
		}
		if lease.timer != nil {
			lease.timer.Stop()
			lease.timer = nil
		}
		lease.phase = xrLeaseReleased
		delete(h.xr.leases, k)
		releases = append(releases, lease)
	}
	h.xr.mu.Unlock()
	h.xrDeliverReleases(releases)
}

// xrActiveHeadsetClient is the headset connection that is wearing, can present and not expired, if any.
func (h *Hub) xrActiveHeadsetClient() *client {
	now := h.xrNow()
	h.xr.mu.Lock()
	defer h.xr.mu.Unlock()
	if hs := h.xrActiveHeadsetLocked(now); hs != nil {
		return hs.client
	}
	return nil
}

// xrBroadcastLease tells Mac desktops and XR-capable clients about an alert lease. mute_mac_banner is the
// Mac instruction: true keeps the list and mutes banners, false restores banners.
func (h *Hub) xrBroadcastLease(lease *xrAlertLease, phase string, until time.Time, muteMac bool) {
	msg := map[string]any{
		"type":            "alert_lease",
		"interaction_id":  lease.id,
		"phase":           phase,
		"mute_mac_banner": muteMac,
	}
	if !lease.createdAt.IsZero() {
		msg["created_at"] = lease.createdAt.UTC().Format(time.RFC3339Nano)
	}
	if !until.IsZero() {
		msg["until"] = until.UTC().Format(time.RFC3339Nano)
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.desktop || c.declaresXR() {
			queue(c, b)
		}
	}
}

// notifyRecipientFilter narrows notifyWSFrom for XR arbitration. The zero value keeps every recipient.
type notifyRecipientFilter struct {
	acceptClient func(*client) bool
	acceptDevice func(string) bool
	noRings      bool
	noWeb        bool
}

// xrPhoneFilter is the complement of the active headset: phone sockets, rings, web push and Mac banners
// (minus the headset credential itself) get the card when the lease is released.
func xrPhoneFilter(hs *client) notifyRecipientFilter {
	device := ""
	pushDevice := ""
	if hs != nil {
		device, pushDevice = hs.device, hs.pushDevice
	}
	return notifyRecipientFilter{
		acceptClient: func(c *client) bool {
			if c == hs || c.isXRHeadset() {
				return false
			}
			return device == "" || c.device != device
		},
		acceptDevice: func(d string) bool {
			return d != "" && d != device && d != pushDevice
		},
	}
}

func xrHeadsetOnlyFilter(hs *client) notifyRecipientFilter {
	return notifyRecipientFilter{
		acceptClient: func(c *client) bool { return c == hs },
		noRings:      true,
		noWeb:        true,
	}
}

func clientHasFeatures(c *client, features []string) bool {
	if len(features) == 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range features {
		if !c.meta.features[f] {
			return false
		}
	}
	return true
}

// xrSkipHeadsetPush excludes the headset's own push registration when the phone/other endpoints are pushed.
func xrSkipHeadsetPush(hs *client) func(Device) bool {
	device, pushDevice := "", ""
	if hs != nil {
		device, pushDevice = hs.device, hs.pushDevice
	}
	return func(d Device) bool {
		return device != "" && (d.Credential == device || d.CredentialID == device || d.DeviceID == device) ||
			pushDevice != "" && d.DeviceID == pushDevice
	}
}

// xrNotifyInteraction offers a new approval/reminder card to the active headset first (headset_presence.go).
// It returns (outcome, true) when arbitration took over; false runs the ordinary phone-first path.
func (h *Hub) xrNotifyInteraction(owner string, ix proto.Interaction, build localized, policy pushPolicy, fn func(NotifyPrefs) bool, quiet quietRule, only func(Device) bool, features []string) (pushOutcome, bool) {
	capability := ""
	if len(features) > 0 {
		capability = features[0]
	}
	var accepted wsReach
	taken := h.xrBeginLease(ix.ID, ix.CreatedAt, ix.ExpiresAt,
		func(hs *client) bool {
			if !hs.takesNotify(capability) || !clientHasFeatures(hs, features) {
				return false
			}
			accepted = h.notifyWSFromFiltered(owner, "interaction", build, fn, quiet, xrHeadsetOnlyFilter(hs), features...)
			return accepted.selected > 0
		},
		func(hs *client) {
			skip := xrSkipHeadsetPush(hs)
			combinedOnly := func(d Device) bool {
				if only != nil && !only(d) {
					return false
				}
				return !skip(d)
			}
			selected, _, held, tracker, burstRes := h.push.sendCardTracked(owner, policy, build, ix.ID, fn, quiet, combinedOnly, true, h.pushZeroAccepted)
			var ws wsReach
			if held == "" {
				ws = h.notifyWSFromFiltered(owner, "interaction", build, fn, quiet, xrPhoneFilter(hs), features...)
				tracker.setLiveDelivered(ws.liveDelivered)
			}
			h.push.settleBurst(burstRes, held == "" && selected+ws.selected > 0)
		})
	if !taken {
		return pushOutcome{}, false
	}
	return pushOutcome{devices: accepted.selected, reachable: 1}, true
}

// xrNotifyDecide offers a to-do decision reminder card (notifyDecideFor) to the active headset first and
// escalates to the phone on the same lease rules as interaction cards.
func (h *Hub) xrNotifyDecide(owner, card string, build localized, policy pushPolicy, collapse string, fn func(NotifyPrefs) bool, quiet quietRule) bool {
	id := card
	if id == "" {
		id = policy.notificationID
	}
	if id == "" {
		id = collapse
	}
	var accepted wsReach
	taken := h.xrBeginLease(id, time.Time{}, time.Time{},
		func(hs *client) bool {
			if !hs.takesNotify("") {
				return false
			}
			accepted = h.notifyWSFromFiltered(owner, "assistant", build, fn, quiet, xrHeadsetOnlyFilter(hs))
			return accepted.selected > 0
		},
		func(hs *client) {
			skip := xrSkipHeadsetPush(hs)
			only := func(d Device) bool { return !skip(d) }
			var sent func(Device)
			if card != "" {
				sent = func(d Device) {
					if hasFeature(d, featureWithdraw) {
						h.push.ownerCardPushedTo(card, d.DeviceID)
					}
				}
			}
			selected, _, held, tracker, burstRes := h.push.sendFromPolicyTracked(owner, policy, build, collapse, fn, quiet, only, sent, true, h.pushZeroAccepted)
			var ws wsReach
			if held == "" {
				ws = h.notifyWSFromFiltered(owner, "assistant", build, fn, quiet, xrPhoneFilter(hs))
				tracker.setLiveDelivered(ws.liveDelivered)
			}
			h.push.settleBurst(burstRes, held == "" && selected+ws.selected > 0)
		})
	_ = accepted
	return taken
}

// ---- voice-source L2 safety gate ----

// voiceRequestSource reports whether r (and rawBody, when already read) marks a voice-originated action.
// Callers can use X-Persona-Input-Source: voice, X-Persona-Voice-Utterance, the existing voice-origin
// header, a voice extension principal, or the JSON voice_utterance / source fields.
func voiceRequestSource(r *http.Request, rawBody []byte) bool {
	if r == nil {
		return false
	}
	p := principalOf(r.Context())
	if p.Role == roleExtension && strings.EqualFold(strings.TrimSpace(p.Extension), "voice") {
		return true
	}
	for _, name := range []string{"X-Persona-Input-Source", "X-Persona-Source", "X-Persona-Input-Mode"} {
		if strings.EqualFold(strings.TrimSpace(r.Header.Get(name)), "voice") {
			return true
		}
	}
	if strings.TrimSpace(r.Header.Get("X-Persona-Voice-Utterance")) != "" {
		return true
	}
	if len(voiceOriginHeaderValues(r.Header)) > 0 {
		return true
	}
	q := r.URL.Query()
	for _, name := range []string{"source", "input_source", "input_mode"} {
		if strings.EqualFold(strings.TrimSpace(q.Get(name)), "voice") {
			return true
		}
	}
	if trimmed := bytes.TrimSpace(rawBody); len(trimmed) > 0 {
		var body map[string]json.RawMessage
		if json.Unmarshal(trimmed, &body) == nil {
			for _, name := range []string{"source", "input_source", "input_mode", "origin"} {
				var s string
				if raw, ok := body[name]; ok && json.Unmarshal(raw, &s) == nil && strings.EqualFold(strings.TrimSpace(s), "voice") {
					return true
				}
			}
			if raw, ok := body["voice_utterance"]; ok {
				v := bytes.TrimSpace(raw)
				if len(v) > 0 && string(v) != "null" && string(v) != "false" {
					return true
				}
			}
		}
	}
	return false
}

// voiceInteractionIsL2 classifies whether an interaction is a high-risk L2 decision: outward, money,
// irreversible, in-person, unknown class, outward write, irreversible question, secret, or an approval-like
// card (plan / permission / screen).
func voiceInteractionIsL2(ix proto.Interaction) bool {
	if ix.OutwardWrite || ix.Secret || ix.OwnerProposal {
		return true
	}
	if ix.Reversible != nil && !*ix.Reversible {
		return true
	}
	switch ix.DecisionClass {
	case proto.DecisionOutward, proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson:
		return true
	case proto.DecisionDirection, proto.DecisionOwnerKnows:
	default:
		if ix.DecisionClass != "" {
			return true // unknown decision class fails closed
		}
	}
	switch ix.Kind {
	case proto.IxPermission, proto.IxPlan, proto.IxScreen:
		return true
	}
	switch strings.ToLower(ix.ToolName) {
	case proto.SecretRunTool, proto.SecretHandoffTool, proto.CommandInputTool, "secret_store", "personal_unlock", "auth_relay", "ui_confirm":
		return true
	}
	return false
}

// voiceResolutionIsApproval reports whether r allows, approves or otherwise acts (rather than only declining).
func voiceResolutionIsApproval(res proto.Resolution) bool {
	if res.Allow != nil && *res.Allow || res.Approve != nil && *res.Approve {
		return true
	}
	if proto.SecretHandoffDeclines(res) {
		return false
	}
	return res.Always || res.AlwaysAllow != nil || res.Mode != "" || res.Action != ""
}

// voiceResolutionNeedsGesture says whether a voice-originated resolution must be refused in favour of a
// pinch/gesture confirmation on screen. Declines are always allowed; cardless shortcuts (Always /
// AlwaysAllow) are always refused; any non-decline resolution of an L2 interaction is refused.
func voiceResolutionNeedsGesture(ix proto.Interaction, res proto.Resolution) bool {
	if proto.SecretHandoffDeclines(res) {
		return false
	}
	if res.Allow != nil && !*res.Allow || res.Approve != nil && !*res.Approve {
		return false
	}
	if res.Always || res.AlwaysAllow != nil {
		return true
	}
	return voiceInteractionIsL2(ix)
}

func refuseVoiceGesture(w http.ResponseWriter) {
	writeErrCode(w, http.StatusForbidden, codeVoiceGestureRequired, errVoiceGestureRequired)
}

// voiceL2Gate refuses a voice-originated resolve that would approve or act on an L2 card (or an approval of
// an unknown card). It returns true when the request may continue.
func (h *Hub) voiceL2Gate(w http.ResponseWriter, r *http.Request, id string, res proto.Resolution, rawBody []byte) bool {
	if !voiceRequestSource(r, rawBody) {
		return true
	}
	if ix, known := h.pendingInteraction(id); known {
		if voiceResolutionNeedsGesture(ix, res) {
			if h.logger != nil {
				h.logf("voice gate: refused L2 resolve of %s", clip(id, 64))
			}
			refuseVoiceGesture(w)
			return false
		}
		return true
	}
	if voiceResolutionIsApproval(res) {
		if h.logger != nil {
			h.logf("voice gate: refused voice approval of unknown card %s", clip(id, 64))
		}
		refuseVoiceGesture(w)
		return false
	}
	return true
}
