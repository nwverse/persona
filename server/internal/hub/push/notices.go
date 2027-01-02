package push

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// NoticeHost is what delivering a manager's notice needs of the hub: whose the conversations are, which cards are still
// pending, and the connected screens. Whether a notice rings, repeats, waits or drops is decided here, never by the
// host. It is an alias to an unexported struct so this package adds no exported-field record.
type NoticeHost = noticeHost

type noticeHost struct {
	// OwnsRef reports whether manager owns the machine and session a notice names.
	OwnsRef func(manager, machine, session string) bool
	// RefMuted reports whether the owner muted the session a manager's notice names, or its space; the machine may be
	// unnamed. SessionMuted is the same for a session of a named machine.
	RefMuted     func(manager, machine, session string) bool
	SessionMuted func(machine, session string) bool
	// Card finds an interaction that is still pending.
	Card             func(id string) (proto.Interaction, bool)
	MainConversation func(manager, machine, session string) bool
	// ModuleOff reports whether manager's module behind a capability is authoritatively off.
	ModuleOff func(manager, capability string) bool
	// LinkDesktopOnline reports whether the user is at one of manager's computers.
	LinkDesktopOnline func(manager string) bool
	// AgentFinished and AgentNeedsYou tell manager's extensions, which may be shown less than the devices.
	AgentFinished func(manager, machineID, machine, sessionID, title string)
	AgentNeedsYou func(manager, machine string, ix proto.Interaction, summary string)
	// Live shows a notice on the connected screens, keeps it for those away and hands it to the browsers.
	Live func(LiveNotice) Reach
	// OfferHeadset leases a card to the headset the owner wears; ok false when none takes it. ring runs when the lease
	// is released.
	OfferHeadset func(card HeadsetCard, n LiveNotice, ring func(worn Headset)) (reach Reach, ok bool)
}

// LiveNotice is one alert on its way to the screens that are connected or away.
type LiveNotice = liveNotice

type liveNotice struct {
	Manager string
	// Kind is the ws_notify event's kind.
	Kind  string
	Build Localized
	// Wants picks the devices by their settings (nil: every device); Quiet is what their quiet hours do to it.
	Wants func(NotifyPrefs) bool
	Quiet QuietRule
	Log   pushapp.CardLog
	// Features are what a screen must have declared to be shown it.
	Features []string
	// Without is the headset that had the notice first (nil: none).
	Without *Headset
}

// Reach counts the screens an alert was handed to, those that could take its kind, and those away that keep it.
type Reach = reach

type reach struct {
	Selected, Reachable, Kept int
	// Delivered: a socket or a browser took it.
	Delivered bool
}

// Headset names a worn headset by its credential and its push registration.
type Headset = headset

type headset struct{ Device, PushDevice string }

// Is reports whether one of ids names the headset; a nil Headset is nobody.
func (worn *headset) Is(ids ...string) bool {
	return worn != nil && slices.ContainsFunc(ids, func(id string) bool {
		return id != "" && (id == worn.Device || id == worn.PushDevice)
	})
}

// others narrows only to the devices that are not the headset.
func (worn *headset) others(only func(Device) bool) func(Device) bool {
	if worn == nil {
		return only
	}
	return func(d Device) bool {
		return (only == nil || only(d)) && !worn.Is(d.Credential, d.CredentialID, d.DeviceID)
	}
}

// HeadsetCard is the card a headset is offered. A zero time is an unknown one.
type HeadsetCard = headsetCard

type headsetCard struct {
	ID                   string
	CreatedAt, ExpiresAt time.Time
}

// Outcome is where a notice went: the devices selected, reachable and keeping it. A grading, attention or
// structured-dedup hold can create a held-push intercept. A mute or keyless cooldown records a drop without one.
type Outcome = pushburst.NotifyOutcome

// Wants is which devices' settings take a push.
type Wants = wants

type wants struct {
	Kind string        // "" every device | input | done
	Took time.Duration // done: how long the turn took
	Long time.Duration // done: what counts as a long one
}

// Takes decides by one device's settings (nil: every device).
func (w wants) Takes() func(NotifyPrefs) bool {
	switch w.Kind {
	case "input":
		return func(p NotifyPrefs) bool { return p.Input }
	case "done":
		return func(p NotifyPrefs) bool { return p.wantsDone(w.Took, w.Long) }
	}
	return nil
}

// quiet is what quiet hours do to a push of this kind.
func (w wants) quiet() QuietRule {
	switch w.Kind {
	case "done":
		return QuietSkip
	case "input":
		return QuietHush
	}
	return QuietNone
}

// Notices delivers the notices managers, extensions and scripts ask for across the devices' pushes and the live screens.
type Notices struct {
	push *Pusher
	host NoticeHost
}

// Notices binds p to the hub facts a delivery needs.
func (p *Pusher) Notices(host NoticeHost) Notices { return Notices{push: p, host: host} }

func errNoPendingCard() error {
	return &rpc.Error{Code: devicewire.CodeNoDevice, Message: "an input push is for a pending card the manager reported"}
}

// pendingCard is card id of manager from's while it is pending (and, with a createdAt, still that occurrence).
func (n Notices) pendingCard(from, id string, createdAt time.Time) (proto.Interaction, bool) {
	ix, ok := n.host.Card(id)
	if !ok || cmp.Or(ix.Manager, assistantwire.AssistantID) != from || !createdAt.IsZero() && !ix.CreatedAt.Equal(createdAt) {
		return proto.Interaction{}, false
	}
	return ix, true
}

// Deliver delivers what manager from asks (notify.request): an assistant's push, an agent's finished turn, a
// card. Only the center has apps and devices. Only about its own (ownership.go): a card's push is for a card it
// reported that is pending, and the hub pushes its own copy of it; any other push names a machine and session of its
// own, or none. What the extensions are told of it (agent.finished, agent.needs_you) goes to from's only, and the
// devices that muted from (NotifyPrefs.MutedManagers) get none of it.
//
// It returns where an assistant's push, a finished turn, a card, a reply reminder or a decision went: selected device
// routes, offline devices that keep it, a grading/dedup hold, or a delivery-drop reason.
// A card's outcome lets the manager explain an unanswered card (a secret hand-off's expiry names whether any device
// could take its push). The assistant's notify_user tool tells the model whether the notice reached a device route,
// was held or dropped, and counts it as an interruption only when a device took it.
func (n Notices) Deliver(from string, in assistantwire.Notification) (*Outcome, error) {
	switch in.Kind {
	case assistantwire.NotifyInput:
		if in.Interaction == nil {
			return nil, errors.New("an input push needs its interaction")
		}
		ix, ok := n.pendingCard(from, in.Interaction.ID, in.Interaction.CreatedAt)
		if !ok {
			return nil, errNoPendingCard()
		}
		out := n.interaction(from, in, ix)
		return &out, nil
	case assistantwire.NotifyPush, assistantwire.NotifyDone, assistantwire.NotifyReply, assistantwire.NotifyDecide:
		if !n.host.OwnsRef(from, in.DeviceID, in.SessionID) {
			return nil, &rpc.Error{Code: devicewire.CodeNoDevice, Message: fmt.Sprintf("a push about machine %q, session %q: another manager's",
				textfmt.Clip(in.DeviceID, 64), textfmt.Clip(in.SessionID, 64))}
		}
	default:
		return nil, fmt.Errorf("unknown notification kind %q", in.Kind)
	}
	var out Outcome
	switch in.Kind {
	case assistantwire.NotifyPush: // one with an id shows once, sent again however late (a day recap's push)
		return n.assistantPush(from, in)
	case assistantwire.NotifyDone:
		out = n.conversation(from, "done", in, Wants{Kind: "done", Took: time.Duration(in.TookMS) * time.Millisecond, Long: time.Duration(in.LongMS) * time.Millisecond},
			"", "", Policy{Kind: assistantwire.NotifyDone, Level: levelFor(in.Kind, in.Level), RelatedKey: in.RelatedKey, NotificationID: in.ID, TodoID: pushburst.RelatedTodoID(in.RelatedKey, false),
				Done: true, Track: in.Track, GateClass: in.GateClass, ScheduledBriefing: from == assistantwire.AssistantID && in.ScheduledBriefing && n.push.GradingOn()})
	case assistantwire.NotifyReply:
		out = n.reply(from, in)
	case assistantwire.NotifyDecide:
		if in.Todo == nil || in.Todo.ID == "" || in.Todo.AskedAt.IsZero() || in.Todo.Recommend == "" {
			return nil, errors.New("a decision's push needs its to-do, when it was asked and the option its OK takes")
		}
		out = n.decide(from, in, *in.Todo)
	}
	return &out, nil
}

func (n Notices) assistantPush(from string, in assistantwire.Notification) (out *Outcome, err error) {
	wants := Wants{}
	if in.ForCard { // in the place of a card's own push, which the devices' settings for cards take, and nothing once it is over
		ix, pending := n.pendingCard(from, in.CardID, in.CardCreatedAt)
		if !pending {
			return nil, errNoPendingCard()
		}
		in.CardCreatedAt = ix.CreatedAt
		wants.Kind = "input"
	}
	if in.SessionID != "" && n.host.RefMuted(from, in.DeviceID, in.SessionID) {
		// Match POST /api/v1/notify's mute answer. This is not a grading intercept and spends
		// no dedup reservation, so notify_user must not describe it as entering Held pushes.
		return &Outcome{Dropped: interceptReasonMuted}, nil
	}
	if in.Asked && strings.TrimSpace(in.RelatedKey) == "" {
		// Reserve before grading so concurrent identical keyless alerts cannot all pass. The
		// deferred settlement keeps the reservation only after a device route was selected;
		// an error, grading hold, or no-device/filtered outcome releases exactly this token.
		reservation, ok := n.push.reserveKeylessNotify(keylessNotifyKey(from, in.DeviceID, in.SessionID, in.Title, in.Body))
		if !ok {
			return &Outcome{Dropped: interceptReasonNotifyCooldown}, nil
		}
		defer func() {
			delivered := err == nil && out != nil && out.Held == "" && out.Dropped == "" && out.Devices > 0
			n.push.settleKeylessNotify(reservation, delivered)
		}()
	}
	todoReservation, ok := n.push.reserveTodoPushCard(in.RelatedKey, in.CardID)
	if !ok {
		// The same to-do's or concern's push about the same reason/state rang and still waits on the owner.
		return &Outcome{Held: interceptReasonDedup}, nil
	}
	defer func() {
		allowed := err == nil && out != nil && out.Held == "" && out.Dropped == ""
		n.push.settleTodoPush(todoReservation, allowed)
	}()
	policy := Policy{CardLog: n.push.cardLog(from, in.CardOccurrence()), Kind: assistantwire.NotifyPush, Level: levelFor(in.Kind, in.Level), RelatedKey: in.RelatedKey, NotificationID: in.ID, TodoID: pushburst.RelatedTodoID(in.RelatedKey, !in.Asked),
		Depth: in.Depth, Track: in.Track, CardID: in.CardID, DerivedLevel: in.Level == "", Asked: in.Asked, MainConv: n.host.MainConversation(from, in.DeviceID, in.SessionID), GateClass: in.GateClass,
		ScheduledBriefing: from == assistantwire.AssistantID && in.Asked && in.ScheduledBriefing && n.push.GradingOn(),
		UnverifiedP0:      in.UnverifiedP0}
	if assistantwire.PushLinkOK(in.Link) {
		policy.Link = in.Link // anything else is dropped: the push opens what it would without one
	}
	recordingID := pushburst.RecordingID(in.RecordingID)
	if recordingID != "" && n.host.ModuleOff(from, assistantwire.CapabilityMeetingConversation) {
		// The module owning this push's feature is authoritatively off; drop it before device transport.
		return &Outcome{Dropped: pushburst.DropReasonModuleDisabled}, nil
	}
	o := n.conversation(from, "assistant", in, wants, pushburst.ManagerCollapseID(from, in.ID), recordingID, policy)
	return &o, nil
}

// conversation marks a push about a conversation with its collapse and recording IDs and tracks live and offline delivery.
func (n Notices) conversation(owner, kind string, in assistantwire.Notification, wants Wants, collapseID, recordingID string, policy Policy) Outcome {
	todoPushID := ""
	if policy.CardID == "" {
		if id, _, ok := assistantwire.TodoPushKeyParts(policy.RelatedKey); ok {
			todoPushID = id
		}
	}
	build := func(l i18n.Lang) map[string]any {
		p := withInterruption(donePayloadIn(l, in.DeviceID, in.Subtitle, in.SessionID, in.Title, in.Body), summaryInterruption(policy))
		if recordingID != "" {
			p["recording_id"] = recordingID
			if category := assistantwire.RecordingPushCategory(recordingID, policy.RelatedKey); category != "" {
				if aps, ok := p["aps"].(map[string]any); ok {
					aps["category"] = category // a meeting reminder: the iPhone offers End on it (#22604)
				}
			}
		}
		if policy.Link != "" {
			p["link"] = policy.Link // the page it opens (#19126); an app that does not know it opens what it did
		}
		if policy.CardID != "" {
			// Keep both keys for clients that withdraw by interaction ID.
			p["card_id"], p["interaction_id"] = policy.CardID, policy.CardID
		} else if todoPushID != "" {
			// Older clients must not withdraw a to-do just because it is absent from the interaction list.
			p["card_id"], p["todo_id"] = assistantwire.TodoAskCardID(todoPushID), todoPushID
		}
		return p
	}
	card := policy.CardID
	if card == "" && todoPushID != "" {
		card = assistantwire.TodoAskCardID(todoPushID)
	}
	n.host.AgentFinished(owner, in.DeviceID, in.Subtitle, in.SessionID, in.Title)
	policy.Manager, policy.MachineID, policy.SessionID, policy.Title, policy.Body = owner, in.DeviceID, in.SessionID, in.Title, in.Body
	out := n.send(LiveNotice{Manager: owner, Kind: kind, Build: build, Wants: wants.Takes(), Quiet: wants.quiet(), Log: policy.CardLog}, policy, collapseID, card)
	if policy.ScheduledBriefing && out.Held == "" {
		out.GradingBasis = assistantwire.GradingBasisScheduledBriefing
	}
	return out
}

func (n Notices) reply(owner string, in assistantwire.Notification) Outcome {
	build := func(l i18n.Lang) map[string]any {
		return donePayloadIn(l, in.DeviceID, in.Subtitle, in.SessionID, in.Title, in.Body)
	}
	wants := Wants{Kind: "input"}
	policy := Policy{Kind: assistantwire.NotifyReply, Level: assistantwire.LevelP0, RelatedKey: pushburst.ReplyKey(in.SessionID, in.Body, in.RelatedKey), NotificationID: in.ID, Title: in.Title, Body: in.Body, GateClass: assistantwire.PushGateUrgent}
	return n.send(LiveNotice{Manager: owner, Kind: "reply", Build: build, Wants: wants.Takes(), Quiet: wants.quiet()}, policy, "", "")
}

func (n Notices) decide(owner string, in assistantwire.Notification, todo assistantwire.NotifyTodo) (out Outcome) {
	key := strings.TrimSpace(in.RelatedKey)
	if _, id, _, ok := structuredPushKeyParts(key); !ok || id != todo.ID {
		// One key a round: the same decision does not ring twice in 12 hours, but a new round of it (asked again) does.
		key = "todo:" + todo.ID + "@" + todo.AskedAt.UTC().Format(time.RFC3339Nano)
	}
	todoReservation, ok := n.push.reserveTodoPush(key)
	if !ok {
		return Outcome{Held: interceptReasonDedup} // the same to-do's decision rang and still waits on the owner
	}
	defer func() {
		n.push.settleTodoPush(todoReservation, out.Held == "")
	}()
	// To-do withdrawals use their own card ID so older apps keep them through interaction refreshes.
	card := assistantwire.TodoAskCardID(todo.ID)
	build := func(i18n.Lang) map[string]any {
		p := decidePayloadIn(owner, in.DeviceID, in.Subtitle, in.SessionID, in.Title, in.Body, todo)
		p["card_id"] = card
		return p
	}
	wants := Wants{Kind: "input"}
	sum := sha256.Sum256([]byte("todo_decide\x00" + todo.ID))
	policy := Policy{Kind: assistantwire.NotifyDecide, Level: assistantwire.LevelP0, RelatedKey: key, NotificationID: in.ID, Title: in.Title, Body: in.Body, GateClass: assistantwire.PushGateDecision}
	live := LiveNotice{Manager: owner, Kind: "assistant", Build: build, Wants: wants.Takes(), Quiet: wants.quiet()}
	return n.headsetFirst(HeadsetCard{ID: card}, live, func(live LiveNotice) Outcome {
		return n.send(live, policy, "td_"+hex.EncodeToString(sum[:12]), card)
	})
}

func (n Notices) interaction(owner string, in assistantwire.Notification, ix proto.Interaction) (out Outcome) {
	level, machine := in.Level, in.Subtitle
	switch level {
	case assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2:
	default:
		level = assistantwire.LevelP0 // none, or one this hub does not know: a card interrupts
	}
	key := strings.TrimSpace(in.RelatedKey)
	if key == "" {
		key = "ix:" + ix.ID
	}
	todoReservation, ok := n.push.reserveTodoPushCard(key, ix.ID)
	if !ok {
		return Outcome{Held: interceptReasonDedup}
	}
	defer func() {
		n.push.settleTodoPush(todoReservation, out.Held == "")
	}()
	build := func(l i18n.Lang) map[string]any { return interactionPayloadAt(l, ix, machine, level) }
	summary := ix.Summary
	if ix.Private { // a Just me turn's card: what it asks stays in the app
		summary = ""
	}
	n.host.AgentNeedsYou(owner, machine, ix, summary)
	wants := Wants{Kind: "input"}
	live := LiveNotice{Manager: owner, Kind: "interaction", Build: build, Wants: wants.Takes(), Quiet: wants.quiet(),
		Log: n.push.cardLog(owner, assistantwire.InteractionOccurrence(ix.ID, ix.CreatedAt))}
	var only func(Device) bool
	if ix.Kind == proto.IxElicitation {
		only, live.Features = takesElicitation, []string{featureElicitation}
	} else {
		live.Wants = AlertWanted(live.Wants, in.LinkCovered && n.host.LinkDesktopOnline(owner))
	}
	var claim pushburst.ScreenReservation
	if n.push != nil {
		settle, ring := n.push.burst.ReserveSecret(n.push.now(), owner, ix, level)
		if !ring {
			return Outcome{Held: "secret_batch"}
		}
		if settle != nil {
			defer func() { settle(out.Devices > 0) }()
		}
		if pushburst.SynthesizedScreen(ix) {
			var ring bool
			claim, ring = n.push.burst.ReserveScreen(n.push.now(), owner, ix, level)
			only = func(Device) bool {
				current, ok := n.host.Card(ix.ID)
				return ring && ok && current.CreatedAt.Equal(ix.CreatedAt)
			}
		}
	}
	policy := Policy{CardLog: live.Log, Kind: assistantwire.NotifyInput, Level: level, RelatedKey: key, NotificationID: in.ID, Title: summary, Depth: in.Depth, Track: in.Track, GateClass: in.GateClass}
	return n.headsetFirst(HeadsetCard{ID: ix.ID, CreatedAt: ix.CreatedAt, ExpiresAt: ix.ExpiresAt}, live, func(live LiveNotice) Outcome {
		selected, reachable, held, tracker, burstRes := n.push.sendCardTracked(owner, policy, build, ix.ID, live.Wants, live.Quiet, live.Without.others(only), true, nil)
		claim.Settle(selected > 0)
		return n.finish(live, selected, reachable, held, tracker, burstRes)
	})
}

// Alert pushes build to the devices under policy and shows live on the connected screens, and counts both.
func (n Notices) Alert(live LiveNotice, policy Policy, build Localized, collapse string) Outcome {
	selected, reachable, held, tracker, burstRes := n.push.sendFromPolicyTracked(live.Manager, policy, build, collapse, live.Wants, live.Quiet, nil, nil, true, nil)
	return n.finish(live, selected, reachable, held, tracker, burstRes)
}

// send pushes live's notice to the devices, then shows it on the connected screens. card names the assistant's own card
// it is about ("": none), whose push is taken back once the card is over.
func (n Notices) send(live LiveNotice, policy Policy, collapse, card string) Outcome {
	var sent func(Device)
	if card != "" {
		sent = func(d Device) {
			if HasFeature(d, featureWithdraw) {
				n.push.ownerCardPushedTo(card, d.DeviceID)
			}
		}
	}
	selected, reachable, held, tracker, burstRes := n.push.sendFromPolicyTracked(live.Manager, policy, pushburst.WithKind(live.Kind, live.Build), collapse, live.Wants, live.Quiet, live.Without.others(nil), sent, true, nil)
	return n.finish(live, selected, reachable, held, tracker, burstRes)
}

func (n Notices) finish(live LiveNotice, selected, reachable int, held string, tracker *pushDeliveryTracker, burstRes pushburst.Reservation) Outcome {
	var screens Reach
	if held == "" {
		screens = n.host.Live(live)
		n.push.settleDelivery(tracker, burstRes, screens.Delivered, selected+screens.Selected > 0)
	}
	return Outcome{Devices: selected + screens.Selected, Reachable: reachable + screens.Reachable, Kept: screens.Kept, Held: held}
}

// headsetFirst offers a card to the headset the owner wears (hub/push/headsetalert). ring is the ordinary alert: now when no
// headset takes the card, and to everything but the headset when it does not show the card in time or is taken off.
func (n Notices) headsetFirst(card HeadsetCard, live LiveNotice, ring func(LiveNotice) Outcome) Outcome {
	reach, ok := n.host.OfferHeadset(card, live, func(worn Headset) {
		rest := live
		rest.Without = &worn
		ring(rest)
	})
	if ok {
		return Outcome{Devices: reach.Selected, Reachable: reach.Reachable}
	}
	return ring(live)
}

// Choice decides per device whether its settings take n now and whether it goes without a sound. The clock, the user's
// zone and the attention mode are read here, once, so the caller may hold its own locks when it asks.
func (p *Pusher) Choice(n LiveNotice) func(device, credential string) (ok, quiet bool) {
	wants := AlertWanted(n.Wants, p.OnDesktop())
	now, loc := time.Now(), (*time.Location)(nil)
	if n.Quiet != QuietNone && p != nil {
		now = p.now()
		if p.userLoc != nil {
			loc = p.userLoc()
		}
	}
	hushAll := n.Quiet == QuietHushAll || p.attentionHushes() // the stricter of quiet mode and quiet hours
	return func(device, credential string) (ok, quiet bool) {
		prefs := defaultPrefs()
		if p != nil {
			prefs = p.notifyPrefs(device, credential)
		}
		if prefs.mutes(n.Manager) || !wants(prefs) {
			return false, false
		}
		quiet = n.Quiet != QuietNone && prefs.Quiet.activeAt(now, loc)
		return !(quiet && n.Quiet == QuietSkip), quiet || hushAll
	}
}

func (p *Pusher) cardLog(owner, key string) pushapp.CardLog {
	if p == nil {
		return pushapp.CardLog{}
	}
	return p.cardWrites.Log(owner, key)
}
