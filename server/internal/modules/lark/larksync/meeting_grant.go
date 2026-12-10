package larksync

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The owner's identity for a meeting (docs/extensions/bots.md "When Feishu refuses the bot's audio"): Feishu refuses
// some meetings' live audio to the bot's app identity (121005) and opens it to a person who may see the meeting. The
// meeting bot then asks as the owner, with the owner's user access token for the primary bot's app.
//
// That token is the primary bot's binding for the owner's account: the same grant the daily sync reads with, kept
// sealed in bots.feishu.sync.bindings and refreshed by accessToken under the binding's one refresh lock, so the meeting
// and the sync never refresh one grant twice (the platform rotates the refresh token; two holders of one grant knock
// each other out). The hub never reads or copies lark-cli's grant: lark-cli's authorization is a grant of its own.
//
// When there is no such grant, or it lacks the meeting's scope, or its refresh token was refused, the owner authorizes
// with one tap: AskOwner starts a device authorization (no redirect URL, no Persona sign-in in Feishu's browser) for
// the meeting's scope only, plus offline_access and the scopes the binding already has, and polls it in the background.
// A binding it makes is not synced daily until the owner turns that on.

// MeetingScope is the user scope the realtime meeting endpoint needs when it is asked as the owner.
const MeetingScope = "vc:meeting.bot.realtime:write"

// scopeOffline is the scope that brings a refresh token.
const scopeOffline = "offline_access"

// ownerPollMin is the least wait between two polls of the owner's device authorization.
const ownerPollMin = 5 * time.Second

// ownerAsk is the owner's device authorization under way: the page it opens, when it runs out, and who waits for it.
type ownerAsk struct {
	link    string
	expires time.Time
	waiters []func()
}

// OwnerToken is the owner's user access token for the primary bot's app when the owner's grant there holds scope:
// refreshed first when it ends soon or is refused (the token a call saw refused), silently. ok is false, err nil, when
// there is no such grant to use (never given, given without scope, or its refresh token refused or run out): the
// caller may ask the owner (AskOwner). err is a failure worth trying again later (the network, the database).
func (s *Service) OwnerToken(ctx context.Context, ownerOpenID, scope, refused string) (token string, ok bool, err error) {
	if !s.available() || strings.TrimSpace(ownerOpenID) == "" {
		return "", false, nil
	}
	st, err := s.load(ctx)
	if err != nil {
		return "", false, err
	}
	key := ""
	for _, b := range st.bindings {
		if b.BotID != larksyncwire.PrimaryBot || b.pending() {
			continue
		}
		if a := st.account(b.AccountID); a != nil && a.OpenID == ownerOpenID {
			if !b.authorized() || b.Health == larksyncwire.HealthNeedsReauth || !slices.Contains(b.GrantedScopes, scope) {
				return "", false, nil
			}
			key = b.Key
			break
		}
	}
	if key == "" {
		return "", false, nil
	}
	tok, err := s.accessToken(ctx, key, refused)
	if err != nil {
		if errorKindOf(err) == larksyncwire.ErrKindInvalidGrant {
			return "", false, nil
		}
		return "", false, err
	}
	return tok, true, nil
}

// AskOwner starts the owner's authorization of the primary bot's app for scope and gives the page that completes it
// with one tap; done is called once the grant is in (on its own goroutine). An authorization already under way is
// shared: its page again, and done joins the ones waiting. It fails when the device flow is not offered.
func (s *Service) AskOwner(ctx context.Context, scope string, done func()) (string, error) {
	if !s.available() {
		return "", errUnavailable
	}
	ua := s.getUserAuth()
	if ua == nil {
		return "", errUnavailable
	}
	now := s.clock()
	s.ownerMu.Lock()
	if a := s.ownerAsk; a != nil && now.Before(a.expires) {
		if done != nil {
			a.waiters = append(a.waiters, done)
		}
		link := a.link
		s.ownerMu.Unlock()
		return link, nil
	}
	s.ownerMu.Unlock()

	st, err := s.load(ctx)
	if err != nil {
		return "", err
	}
	app, err := s.app(ctx, &st, larksyncwire.PrimaryBot)
	if err != nil {
		return "", err
	}
	// Only what is needed: the meeting's scope and a refresh token, plus what the owner's grant on this app already
	// holds, so authorizing again never narrows what the daily sync reads with.
	scopes := []string{scope, scopeOffline}
	for _, b := range st.bindings {
		if b.BotID == larksyncwire.PrimaryBot && b.authorized() {
			for _, sc := range b.GrantedScopes {
				if !slices.Contains(scopes, sc) {
					scopes = append(scopes, sc)
				}
			}
		}
	}
	ch, err := ua.DeviceBegin(ctx, app, scopes)
	if err != nil {
		return "", err
	}
	expires := time.Duration(ch.ExpiresIn) * time.Second
	if expires <= 0 {
		expires = authFor
	}
	interval := max(time.Duration(ch.Interval)*time.Second, ownerPollMin)
	if s.ownerPoll > 0 {
		interval = s.ownerPoll // tests
	}
	a := &ownerAsk{link: ch.URL, expires: now.Add(expires)}
	if done != nil {
		a.waiters = append(a.waiters, done)
	}
	s.ownerMu.Lock()
	if cur := s.ownerAsk; cur != nil && now.Before(cur.expires) { // another meeting asked meanwhile: share its page
		if done != nil {
			cur.waiters = append(cur.waiters, done)
		}
		link := cur.link
		s.ownerMu.Unlock()
		return link, nil
	}
	s.ownerAsk = a
	s.ownerMu.Unlock()
	s.host.Audit(ctx, auditAuthorize, map[string]any{"bot_id": larksyncwire.PrimaryBot, "mode": modeDevice, "purpose": "meeting"})
	go s.pollOwner(context.WithoutCancel(ctx), a, app, ch.DeviceCode, interval)
	return a.link, nil
}

// pollOwner polls the owner's device authorization a until it is done, refused or runs out. Done binds the grant to
// the primary bot (a new binding is not synced daily) and tells the waiters.
func (s *Service) pollOwner(ctx context.Context, a *ownerAsk, app larksyncwire.App, deviceCode string, interval time.Duration) {
	finish := func() []func() {
		s.ownerMu.Lock()
		defer s.ownerMu.Unlock()
		if s.ownerAsk == a {
			s.ownerAsk = nil
		}
		return a.waiters
	}
	if base := s.host.RunContext(); base != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(base, cancel)
		defer stop()
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			finish()
			return
		case <-timer.C:
		}
		if !s.clock().Before(a.expires) {
			finish()
			s.host.Logf("lark sync: the owner's meeting authorization ran out untapped")
			return
		}
		res, err := s.getUserAuth().DevicePoll(ctx, app, deviceCode)
		switch {
		case err != nil:
			// the network, or a rate limit: asked again on the next poll
			var le *larksyncwire.Error
			if errors.As(err, &le) && le.RetryAfter > interval {
				interval = le.RetryAfter
			}
		case res.Status == larksyncwire.DevicePending:
		case res.Status == larksyncwire.DeviceSlowDown:
			interval += 5 * time.Second
		case res.Status == larksyncwire.DeviceDone:
			if _, err := s.adoptAs(ctx, larksyncwire.PrimaryBot, "", "", app, res.Token, false); err != nil {
				finish()
				s.host.Logf("lark sync: keeping the owner's meeting authorization failed: %v", err)
				return
			}
			s.host.Logf("lark sync: the owner authorized meetings (scopes %d)", len(res.Token.Scopes))
			for _, w := range finish() {
				go w()
			}
			return
		default: // expired, denied or failed: the meeting goes on as the app
			finish()
			s.host.Logf("lark sync: the owner's meeting authorization ended: %s", res.Status)
			return
		}
		timer.Reset(interval)
	}
}
