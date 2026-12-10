package larksync

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// adoptWithMeeting binds openID to the primary bot with the meeting's scope granted.
func adoptWithMeeting(t *testing.T, w *serviceWorld, openID, access, refresh string, expires time.Duration) string {
	t.Helper()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, openID, access, refresh, expires)
	if _, err := w.svc.change(context.Background(), func(st *syncState) error {
		st.binding(key).GrantedScopes = append(st.binding(key).GrantedScopes, MeetingScope)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return key
}

// The owner's grant is used silently: a token that holds is handed as it is, one that ends soon is refreshed (the
// rotated pair kept, sealed) without asking anyone, and a grant whose refresh is refused, or without the meeting's
// scope, or of someone else, says the owner must authorize.
func TestOwnerTokenSilentUseAndRefresh(t *testing.T) {
	ctx := context.Background()
	w := newServiceWorld(t)

	if tok, ok, err := w.svc.OwnerToken(ctx, "ou_owner", MeetingScope, ""); tok != "" || ok || err != nil {
		t.Fatalf("never granted: %q %v %v, want not ok", tok, ok, err)
	}

	// A binding of the daily sync without the meeting's scope does not do.
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_owner", "acc-docs", "ref-docs", 2*time.Hour)
	if _, ok, err := w.svc.OwnerToken(ctx, "ou_owner", MeetingScope, ""); ok || err != nil {
		t.Fatalf("grant without the meeting's scope: ok %v err %v, want not ok", ok, err)
	}

	key = adoptWithMeeting(t, w, "ou_owner", "acc-1", "ref-1", 2*time.Hour)
	if tok, ok, err := w.svc.OwnerToken(ctx, "ou_owner", MeetingScope, ""); tok != "acc-1" || !ok || err != nil {
		t.Fatalf("valid grant: %q %v %v, want acc-1", tok, ok, err)
	}
	if n := w.ua.refreshes.Load(); n != 0 {
		t.Fatalf("a valid token was refreshed %d times", n)
	}
	if _, ok, _ := w.svc.OwnerToken(ctx, "ou_other", MeetingScope, ""); ok {
		t.Fatal("someone else's open id got the owner's token")
	}

	// Ending within refreshAt: refreshed silently, and the rotated pair is what is kept.
	w.advance(2*time.Hour - refreshAt + time.Minute)
	tok, ok, err := w.svc.OwnerToken(ctx, "ou_owner", MeetingScope, "")
	if tok != "acc-ref-1+" || !ok || err != nil {
		t.Fatalf("expiring grant: %q %v %v, want the refreshed acc-ref-1+", tok, ok, err)
	}
	b := w.binding(t, key)
	if refresh, _ := w.svc.open(b.RefreshTokenEnc); refresh != "ref-1+" {
		t.Fatalf("kept refresh token %q, want the rotated ref-1+", refresh)
	}
	noSecretIn(t, "binding", marshalJSON(t, b), "acc-ref-1+", "ref-1+")

	// A token a call saw refused is refreshed even when it does not end soon.
	if tok, ok, _ := w.svc.OwnerToken(ctx, "ou_owner", MeetingScope, "acc-ref-1+"); tok != "acc-ref-1++" || !ok {
		t.Fatalf("refused token: %q %v, want the refreshed acc-ref-1++", tok, ok)
	}

	// The refresh token refused (used elsewhere, revoked, run out): the owner must authorize again.
	w.ua.mu.Lock()
	w.ua.refresh = func(larksyncwire.App, string) (larksyncwire.Token, error) {
		return larksyncwire.Token{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "refresh", Code: 20064}
	}
	w.ua.mu.Unlock()
	w.advance(3 * time.Hour)
	if tok, ok, err := w.svc.OwnerToken(ctx, "ou_owner", MeetingScope, ""); tok != "" || ok || err != nil {
		t.Fatalf("refused refresh: %q %v %v, want not ok without an error", tok, ok, err)
	}
	if h := w.binding(t, key).Health; h != larksyncwire.HealthNeedsReauth {
		t.Fatalf("binding health %q, want needs_reauth", h)
	}
	for _, line := range w.host.logged() {
		noSecretIn(t, "log", line, "acc-1", "ref-1", "acc-ref-1+", "ref-1+")
	}
}

// AskOwner starts one device authorization for the meeting's scope only (plus offline_access and what the owner's
// grant on the app already holds); a second ask while it runs shares its page; once the owner confirms, the grant is
// bound to the primary bot without turning on the daily sync, and every waiter is told.
func TestAskOwnerOneAuthorizationBindsWithoutSync(t *testing.T) {
	ctx := context.Background()
	w := newServiceWorld(t)
	w.svc.ownerPoll = 10 * time.Millisecond
	var begun atomic.Int32
	var scopes []string
	w.ua.mu.Lock()
	w.ua.devicePoll = []larksyncwire.DevicePoll{
		{Status: larksyncwire.DevicePending},
		{Status: larksyncwire.DeviceDone, Token: larksyncwire.Token{AccessToken: "acc-meet", RefreshToken: "ref-meet",
			ExpiresAt: w.now().Add(2 * time.Hour), OpenID: "ou_owner", TenantKey: "t1", Name: "Owner",
			Scopes: []string{MeetingScope, scopeOffline}}},
	}
	w.ua.mu.Unlock()
	ua := &countingUserAuth{fakeUserAuth: w.ua, begun: &begun, scopes: &scopes}
	w.svc.userAuth = ua

	told := make(chan struct{}, 2)
	tell := func() { told <- struct{}{} }
	link, err := w.svc.AskOwner(ctx, MeetingScope, tell)
	if err != nil || link != "https://accounts.example.com/device?code=UC" {
		t.Fatalf("AskOwner = %q, %v", link, err)
	}
	link2, err := w.svc.AskOwner(ctx, MeetingScope, tell)
	if err != nil || link2 != link {
		t.Fatalf("second AskOwner = %q, %v; want the same page", link2, err)
	}
	if n := begun.Load(); n != 1 {
		t.Fatalf("device authorizations begun = %d, want 1", n)
	}
	if !slices.Equal(scopes, []string{MeetingScope, scopeOffline}) {
		t.Fatalf("scopes asked = %v, want only the meeting's and offline_access", scopes)
	}

	timeout := time.After(5 * time.Second)
	for i := range 2 {
		select {
		case <-told:
		case <-timeout:
			t.Fatalf("waiters told %d times, want 2", i)
		}
	}
	tok, ok, err := w.svc.OwnerToken(ctx, "ou_owner", MeetingScope, "")
	if tok != "acc-meet" || !ok || err != nil {
		t.Fatalf("token after the owner confirmed: %q %v %v", tok, ok, err)
	}
	st, _ := w.svc.load(ctx)
	for _, b := range st.bindings {
		if b.BotID == larksyncwire.PrimaryBot && !b.pending() && b.Enabled {
			t.Fatalf("the meeting's authorization turned on the daily sync: %+v", b.Key)
		}
	}
	w.svc.ownerMu.Lock()
	left := w.svc.ownerAsk
	w.svc.ownerMu.Unlock()
	if left != nil {
		t.Fatal("the finished authorization is still under way")
	}
	for _, line := range w.host.logged() {
		noSecretIn(t, "log", line, "acc-meet", "ref-meet", "device_secret")
	}
}

// An owner who already lets the daily sync read keeps those scopes when authorizing for meetings, and the daily sync
// stays on.
func TestAskOwnerKeepsTheSyncsScopes(t *testing.T) {
	ctx := context.Background()
	w := newServiceWorld(t)
	w.svc.ownerPoll = time.Hour // never polled in this test
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_owner", "acc-docs", "ref-docs", 2*time.Hour)
	var begun atomic.Int32
	var scopes []string
	w.svc.userAuth = &countingUserAuth{fakeUserAuth: w.ua, begun: &begun, scopes: &scopes}
	if _, err := w.svc.AskOwner(ctx, MeetingScope, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(scopes, MeetingScope) || !slices.Contains(scopes, scopeOffline) {
		t.Fatalf("scopes asked %v lack the meeting's", scopes)
	}
	for _, sc := range larksyncwire.ScopesFor(larksyncwire.TierDocs) {
		if !slices.Contains(scopes, sc) {
			t.Fatalf("scopes asked %v drop the sync's %s", scopes, sc)
		}
	}
	if !w.binding(t, key).Enabled {
		t.Fatal("asking for meetings turned the daily sync off")
	}
}

// A device flow the platform does not offer fails the ask: the meeting goes on as the app.
func TestAskOwnerWithoutDeviceFlow(t *testing.T) {
	w := newServiceWorld(t)
	w.ua.mu.Lock()
	w.ua.deviceErr = &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Op: "device", Msg: "not offered"}
	w.ua.mu.Unlock()
	if link, err := w.svc.AskOwner(context.Background(), MeetingScope, nil); err == nil || link != "" {
		t.Fatalf("AskOwner = %q, %v; want an error", link, err)
	}
	w.svc.ownerMu.Lock()
	left := w.svc.ownerAsk
	w.svc.ownerMu.Unlock()
	if left != nil {
		t.Fatal("a failed ask left an authorization under way")
	}
}

// countingUserAuth counts device authorizations begun and keeps the scopes the last one asked for.
type countingUserAuth struct {
	*fakeUserAuth
	begun  *atomic.Int32
	scopes *[]string
}

func (c *countingUserAuth) DeviceBegin(ctx context.Context, app larksyncwire.App, scopes []string) (larksyncwire.DeviceChallenge, error) {
	c.begun.Add(1)
	*c.scopes = slices.Clone(scopes)
	return c.fakeUserAuth.DeviceBegin(ctx, app, scopes)
}

// The extension manager finds the owner's grant by these methods (extmgr ownerGrants).
var _ interface {
	OwnerToken(ctx context.Context, ownerOpenID, scope, refused string) (string, bool, error)
	AskOwner(ctx context.Context, scope string, done func()) (string, error)
} = (*Service)(nil)
