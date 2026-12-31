package push

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/scriptnotify"
)

const (
	// KindAlert is the WebSocket notify event's kind for a notification request (docs/protocol/protocol.md
	// "Notifications over the persistent connection (ws_notify)").
	KindAlert = "alert"
	// notifyCollapse keeps a caller's ids apart from the hub's own (interaction ids).
	notifyCollapse = "notify:"
	// extensionCollapse keeps an extension's (extensionNotifyIDs) apart from every other caller's.
	extensionCollapse = "notify-ext:"
)

// extensionNotifyIDs are what an extension's notification with id goes out under: ws on the WebSocket, collapse on the
// push. The same id from the same extension of the same manager still replaces its earlier alert, but another
// extension's, another manager's or any other caller's does not: ws is longer than a caller's own id may be
// (notifyIDMost), and collapse is not under notifyCollapse.
func extensionNotifyIDs(manager, extension, id string) (ws, collapse string) {
	sum := sha256.New()
	sum.Write([]byte("notify\x00"))
	for _, s := range []string{manager, extension} {
		sum.Write(binary.AppendUvarint(nil, uint64(len(s))))
		sum.Write([]byte(s))
	}
	sum.Write([]byte(id))
	h := hex.EncodeToString(sum.Sum(nil))
	return "ext:" + h, extensionCollapse + h[:32]
}

// FitNotifyBody is the most of a notification's body that fits one push.
func FitNotifyBody(in extwire.NotifyRequest, machine string) string {
	return scriptnotify.FitBody(in, machine, NotifyPayloadMost, pushburst.NotifyPayload)
}

// DeliverRequest sends a validated notification to the devices that take them: the reply is {"sent":true} when a
// recipient is selected, {"sent":false,"held":true,"reason":...} when push grading holds it, or
// {"sent":false,"reason":"muted"|"no_device"|"filtered"}. An error is the caller's
// (a payload too large for APNs). machine is the subtitle:
// the machine's name, "" for none. manager is whose it is (an extension's manager, a computer's for its
// `personad notify` or for a request naming that computer): devices that turned that manager's pushes off skip it;
// "" (no extension and no computer of this hub named) is the hub's own, which no device mutes. localize renders a
// script's notification per language (nil: as it came).
func (n Notices) DeliverRequest(in extwire.NotifyRequest, machine, extID, manager string, localize scriptnotify.Localizer) (wire.NotifyResult, error) {
	// A switched-off alert category takes the same muted answer as a muted session: no payload build, push, WebSocket
	// event or intercept. CategoryOff is set by the handler's AlertCategory resolution (#13402).
	if in.CategoryOff || (in.SessionID != "" && n.host.SessionMuted(in.MachineID.String(), in.SessionID.String())) {
		return wire.NotifyResult{Reason: "muted"}, nil
	}
	defaultIn := scriptnotify.RenderFor(in, machine, n.push.ownerLang(), localize, FitNotifyBody)
	payload := pushburst.NotifyPayload(defaultIn, machine, extID)
	if raw, _ := json.Marshal(payload); len(raw) > NotifyPayloadMost {
		return wire.NotifyResult{}, errors.New("notification is too large")
	}
	id, collapse := string(in.ID), ""
	switch {
	case id != "" && extID != "":
		id, collapse = extensionNotifyIDs(manager, extID, id)
	case id != "":
		collapse = notifyCollapse + id
	}
	build := func(lang i18n.Lang) map[string]any {
		if localize == nil {
			return payload
		}
		return pushburst.NotifyPayload(scriptnotify.RenderFor(in, machine, lang, localize, FitNotifyBody), machine, extID)
	}
	extSubject := extID
	if extID != "" && in.Category != "" {
		extSubject = extID + ":" + in.Category
	}
	policy := Policy{Kind: KindAlert, Level: in.PushLevel, MachineID: in.MachineID.String(), SessionID: in.SessionID.String(), Title: defaultIn.Title, Body: defaultIn.Body, Extension: extSubject}
	if in.ID != "" { // the caller's own id, apart from every other manager's and extension's same id
		policy.RelatedKey = "notify:" + manager + "/" + extID + "/" + string(in.ID)
	}
	// Something that needs you: devices that turned off "Needs you" (prefs.input) get none of these either.
	live := LiveNotice{Manager: manager, Kind: KindAlert, Build: build, Wants: Wants{Kind: "input"}.Takes(), Quiet: QuietNone}
	if in.Destination != nil || in.OccurrenceKey != "" {
		live.Quiet, policy.Link = QuietHush, in.Link
	}
	if id != "" {
		// The WebSocket event carries the id itself (not the push), so an Android phone replaces the earlier alert too.
		live.Build = func(lang i18n.Lang) map[string]any {
			withID := maps.Clone(build(lang))
			withID["id"] = id
			return withID
		}
	}
	out := n.Alert(live, policy, build, collapse)
	if out.Held != "" {
		return wire.NotifyResult{Held: true, Reason: out.Held}, nil
	}
	if reason := pushburst.NotifyReason(out.Devices, out.Reachable); reason != "" {
		return wire.NotifyResult{Reason: reason}, nil
	}
	return wire.NotifyResult{Sent: true}, nil
}
