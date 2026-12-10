package meetingbot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// Asking as the owner (docs/extensions/bots.md "When Feishu refuses the bot's audio"): Feishu refuses some meetings'
// live audio to the bot's app identity (121005 from the realtime endpoint, #28501) and opens it to a person who may see
// the meeting. After the app is refused, the endpoint is asked again as the owner, with the owner's user access token
// for the bot's app:
//
//  1. a token the owner granted (refreshed silently when it must be) is used at once: no card, no message;
//  2. only when there is none to use (never granted, or its refresh was refused) the owner gets one card with a link
//     that authorizes in one tap, at most once per meeting, and only after the join grace (a refusal in the first
//     seconds may be the join race); once the grant is in, the running meeting asks again at once;
//  3. until then, or if the owner never taps, the app's identity goes on as before (probing on #28501's schedule);
//  4. when neither identity gets the audio, the meeting goes on from Feishu's captions (captions_ask.go).
//
// The log says which identity got the endpoint or was refused, never the token or the endpoint's URL.

// Identities the realtime endpoint is asked with, as the log names them.
const (
	identityApp  = "app"
	identityUser = "user"
)

// ownerGrantHost is what the extension manager offers of the owner's grant (extmgr larkMeetingHost); a host without it
// asks as the app only.
type ownerGrantHost interface {
	// OwnerMeetingToken is the owner's user access token, refreshed silently when it ends soon or was refused (refused:
	// the token a call saw refused). ok false (err nil): there is none to use and the owner must authorize.
	OwnerMeetingToken(ctx context.Context, refused string) (token string, ok bool, err error)
	// AskOwnerMeetingGrant starts the owner's one-tap authorization and gives its page; done runs once it is in.
	AskOwnerMeetingGrant(ctx context.Context, done func()) (link string, err error)
}

// userEndpointClient is a meeting client that can ask the realtime endpoint as a user (feishubot.Client).
type userEndpointClient interface {
	RealtimeEndpointAsUser(ctx context.Context, meetingID, userToken string) (larkmeetingwire.RealtimeEndpoint, error)
}

// ownerAsked is the meetings whose owner got the authorization card (by meeting id), so a re-invite or a second
// session of the same meeting never sends a second one.
type ownerAsked struct {
	mu   sync.Mutex
	sent map[string]bool
}

// claim reports whether meetingID's card is still to send, and marks it sent.
func (o *ownerAsked) claim(meetingID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sent[meetingID] {
		return false
	}
	if o.sent == nil {
		o.sent = map[string]bool{}
	}
	o.sent[meetingID] = true
	return true
}

// realtimeState is a session's part in asking for the meeting's live audio as one identity or the other.
type realtimeState struct {
	mu sync.Mutex
	// asUser: the owner's identity got the endpoint last; it is asked first from then on.
	asUser bool
	// granted is the identity that got the endpoint last, for logging a change only.
	granted string
	// wake is signalled when the owner's grant came in: a refused meeting asks again at once.
	wake chan struct{}
	// noGrantLogged: the log said once that the owner has not authorized (the extension asks every few seconds).
	noGrantLogged bool
}

func (r *realtimeState) wakeCh() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wake == nil {
		r.wake = make(chan struct{}, 1)
	}
	return r.wake
}

// realtimeEndpoint asks Feishu for the meeting's realtime endpoint: as the app, and after the app is refused as the
// owner (first as the owner once that identity has worked). refused says the app was refused and the owner's identity
// did not get it either (refused too, or not granted); err is the last failure when there is no endpoint.
func (sess *session) realtimeEndpoint(ctx context.Context, meetingID, recordingID string) (ep larkmeetingwire.RealtimeEndpoint, refused bool, err error) {
	rt := &sess.realtime
	rt.mu.Lock()
	userFirst := rt.asUser
	rt.mu.Unlock()
	if userFirst {
		ep, userTried, uerr := sess.realtimeAsOwner(ctx, meetingID, recordingID)
		if uerr == nil {
			return ep, false, nil
		}
		if userTried {
			rt.mu.Lock()
			rt.asUser = false
			rt.mu.Unlock()
		}
	}
	ep, err = sess.client.RealtimeEndpoint(ctx, meetingID)
	if err == nil && ep.WebSocketURL() != "" {
		sess.realtimeGranted(identityApp, meetingID, recordingID)
		return ep, false, nil
	}
	sess.svc.logf("meetingbot: fetch realtime endpoint failed meeting_id=%s recording=%s identity=%s%s",
		meetingID, recordingID, identityApp, formatRealtimeEndpointFailure(ep, err))
	if !isRealtimeRefused(err) {
		return larkmeetingwire.RealtimeEndpoint{}, false, err
	}
	if userFirst {
		return larkmeetingwire.RealtimeEndpoint{}, true, err // the owner was asked first and did not get it either
	}
	uep, _, uerr := sess.realtimeAsOwner(ctx, meetingID, recordingID)
	if uerr == nil {
		return uep, false, nil
	}
	return larkmeetingwire.RealtimeEndpoint{}, true, err
}

// realtimeAsOwner asks the realtime endpoint as the owner. tried says a user token was sent; a meeting without one
// asks the owner to authorize (once per meeting, past the join grace). A token Feishu refuses as a token is refreshed
// and tried once more.
func (sess *session) realtimeAsOwner(ctx context.Context, meetingID, recordingID string) (ep larkmeetingwire.RealtimeEndpoint, tried bool, err error) {
	grants, ok := sess.svc.host.(ownerGrantHost)
	uc, ok2 := sess.client.(userEndpointClient)
	if !ok || !ok2 {
		return ep, false, errRealtimeRefused
	}
	tok, have, err := grants.OwnerMeetingToken(ctx, "")
	if err != nil {
		sess.svc.logf("meetingbot: the owner's identity is unavailable meeting_id=%s recording=%s: %s",
			meetingID, recordingID, errCategory(err))
		return ep, false, err
	}
	if !have {
		sess.realtime.mu.Lock()
		first := !sess.realtime.noGrantLogged
		sess.realtime.noGrantLogged = true
		sess.realtime.mu.Unlock()
		if first {
			sess.svc.logf("meetingbot: no owner authorization for realtime audio meeting_id=%s recording=%s", meetingID, recordingID)
		}
		sess.askOwnerOnce(ctx, meetingID, recordingID)
		return ep, false, errRealtimeRefused
	}
	ep, err = uc.RealtimeEndpointAsUser(ctx, meetingID, tok)
	if err != nil && botcard.TokenGone(botcard.ErrorCode(err)) {
		if tok, have, _ = grants.OwnerMeetingToken(ctx, tok); have {
			ep, err = uc.RealtimeEndpointAsUser(ctx, meetingID, tok)
		}
	}
	if err == nil && ep.WebSocketURL() != "" {
		sess.realtime.mu.Lock()
		sess.realtime.asUser = true
		sess.realtime.mu.Unlock()
		sess.realtimeGranted(identityUser, meetingID, recordingID)
		return ep, true, nil
	}
	sess.svc.logf("meetingbot: fetch realtime endpoint failed meeting_id=%s recording=%s identity=%s%s",
		meetingID, recordingID, identityUser, formatRealtimeEndpointFailure(ep, err))
	if err == nil {
		err = errRealtimeRefused
	}
	return larkmeetingwire.RealtimeEndpoint{}, true, err
}

// realtimeGranted logs which identity got the endpoint, when it changed.
func (sess *session) realtimeGranted(identity, meetingID, recordingID string) {
	sess.realtime.mu.Lock()
	changed := sess.realtime.granted != identity
	sess.realtime.granted = identity
	sess.realtime.mu.Unlock()
	if changed {
		sess.svc.logf("meetingbot: realtime endpoint granted meeting_id=%s recording=%s identity=%s", meetingID, recordingID, identity)
	}
}

// askOwnerOnce sends the owner the authorization card, once per meeting and only past the join grace; the meeting
// asks again as soon as the owner authorized. The card goes on its own goroutine: the extension's ask is answered now.
func (sess *session) askOwnerOnce(ctx context.Context, meetingID, recordingID string) {
	if !sess.pastRealtimeJoinGrace() {
		return
	}
	grants, ok := sess.svc.host.(ownerGrantHost)
	if !ok || !sess.svc.owners.claim(meetingID) {
		return
	}
	wake := sess.realtime.wakeCh()
	base := context.WithoutCancel(ctx)
	go func() {
		askCtx, cancel := context.WithTimeout(base, meetingCallTimeout)
		defer cancel()
		link, err := grants.AskOwnerMeetingGrant(askCtx, func() {
			sess.svc.logf("meetingbot: the owner authorized realtime audio recording=%s; asking again", recordingID)
			select {
			case wake <- struct{}{}:
			default:
			}
		})
		if err != nil || link == "" {
			sess.svc.logf("meetingbot: cannot ask the owner to authorize recording=%s: %s; going on as the app",
				recordingID, errCategory(err))
			return
		}
		sess.sendOwnerGrantCard(askCtx, recordingID, link)
	}()
}

// sendOwnerGrantCard sends the owner the card whose button authorizes Persona to hear the meeting as them.
func (sess *session) sendOwnerGrantCard(ctx context.Context, recordingID, link string) {
	_, ownerOpenID, _, _, ok := sess.svc.host.BotClient()
	if !ok || ownerOpenID == "" {
		return
	}
	lang := sess.svc.host.UserLang()
	sess.mu.Lock()
	title := sess.topic
	sess.mu.Unlock()
	if title == "" {
		title = i18n.T(lang, "botcard-meeting.default_title")
	}
	card := botcard.NewCard(i18n.T(lang, "botcard-meeting.owner_grant_title"), botcard.Orange, i18n.T(lang, "botcard-meeting.owner_grant_title")).
		Markdown(botcard.EscapeMarkdown(i18n.T(lang, "botcard-meeting.owner_grant_body", i18n.Args{"title": title}))).
		Buttons(botcard.LinkBtn(i18n.T(lang, "botcard-meeting.owner_grant_button"), link)).
		Note(i18n.T(lang, "botcard-meeting.owner_grant_note"))
	sendCtx, cancel := context.WithTimeout(ctx, cardCallTimeout)
	defer cancel()
	if _, _, err := sess.client.SendUser(sendCtx, ownerOpenID, botcard.TypeInteractive, card.JSON(), ownerGrantUUID(recordingID)); err != nil {
		sess.svc.logf("meetingbot: sending the owner's authorization card failed recording=%s: %s", recordingID, errCategory(err))
		return
	}
	sess.svc.logf("meetingbot: asked the owner to authorize realtime audio recording=%s", recordingID)
}

// realtimeWait waits d, or less when the owner's grant came in; false when ctx or done ended first.
func (sess *session) realtimeWait(ctx context.Context, done <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-done:
		return false
	case <-timer.C:
	case <-sess.realtime.wakeCh():
	}
	return true
}

// ownerGrantUUID is the authorization card's send-once id for recording (Feishu takes at most 50 characters).
func ownerGrantUUID(recordingID string) string {
	sum := sha256.Sum256([]byte("persona-owner-grant:" + recordingID))
	return "owner-grant-" + hex.EncodeToString(sum[:16])
}

// errCategory is err as the log may say it: a sanitized category, never its text (which may hold a URL or a token).
func errCategory(err error) string {
	if err == nil {
		return "none"
	}
	var le *larksyncwire.Error
	if errors.As(err, &le) && le != nil && le.Kind != "" {
		return le.Kind
	}
	return classifyRealtimeEndpointFailure(larkmeetingwire.RealtimeEndpoint{}, err).category
}
