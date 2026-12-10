package meetingbot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/modules/lark/feishubot"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Secrets the tests hand out: none may reach a log line.
const (
	testUserToken  = "u-owner-secret-token"
	testUserURL    = "wss://realtime.example.com/ws?ticket=owner-secret-ticket"
	testOwnerLink  = "https://accounts.example.com/device?user_code=UC-SECRET"
	testTenantAuth = "Bearer tok" // the fake Feishu's tenant token
)

// identityFeishu is the fake Feishu with a realtime endpoint that answers the app's identity (the tenant token) and
// the owner's (a user token) apart; everything else is fakeFeishuServer's.
type identityFeishu struct {
	*fakeFeishuServer
	srv *httptest.Server

	mu sync.Mutex
	// asApp and asUser answer the endpoint per identity: a URL, or "" for Feishu's 121005 refusal.
	asApp  func(call int) string
	asUser func(call int, token string) string
	// gone is a user token Feishu refuses as a token (99991663, "invalid access token").
	gone string

	appCalls, userCalls atomic.Int32
}

func newIdentityFeishu(t *testing.T) *identityFeishu {
	t.Helper()
	f := &identityFeishu{fakeFeishuServer: newFakeFeishuServer(t)}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open-apis/vc/v1/realtime/endpoint" {
			f.handle(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		f.mu.Lock()
		asApp, asUser, gone := f.asApp, f.asUser, f.gone
		f.mu.Unlock()
		if gone != "" && auth == "Bearer "+gone {
			f.userCalls.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991663, "msg": "invalid access token"})
			return
		}
		url := ""
		if auth == testTenantAuth {
			if n := int(f.appCalls.Add(1)); asApp != nil {
				url = asApp(n)
			}
		} else if n := int(f.userCalls.Add(1)); asUser != nil {
			url = asUser(n, strings.TrimPrefix(auth, "Bearer "))
		}
		if url == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": feishuRealtimeNoPermission, "msg": "no permission"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"websocket_url": url}})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *identityFeishu) client() *feishubot.Client {
	return feishubot.New("cli_test", "secret", f.srv.URL)
}

// ownerCards are the authorization cards the owner was sent.
func (f *identityFeishu) ownerCards() []sentCardCall {
	f.fakeFeishuServer.mu.Lock()
	defer f.fakeFeishuServer.mu.Unlock()
	var out []sentCardCall
	for _, c := range f.sentCards {
		if strings.Contains(c.Content, i18n.T(i18n.En, "botcard-meeting.owner_grant_title")) {
			out = append(out, c)
		}
	}
	return out
}

// textsTo are the plain text messages sent to openID.
func (f *identityFeishu) textsTo(openID string) []string {
	f.fakeFeishuServer.mu.Lock()
	defer f.fakeFeishuServer.mu.Unlock()
	var out []string
	for _, c := range f.sentCards {
		if c.MsgType == "text" && c.ReceiveID == openID {
			var body struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal([]byte(c.Content), &body)
			out = append(out, body.Text)
		}
	}
	return out
}

// ownerHost is the fake extension manager with the owner's grant (larksync's, in production): a token when the owner
// granted one, a refresh of a refused one, and the one-tap authorization.
type ownerHost struct {
	*fakeHost

	gmu       sync.Mutex
	token     string // "" when the owner has not authorized
	refreshed string // what a refresh of a refused token gives ("" when the refresh is refused)
	asks      int
	waiting   []func()
}

func (h *ownerHost) OwnerMeetingToken(_ context.Context, refused string) (string, bool, error) {
	h.gmu.Lock()
	defer h.gmu.Unlock()
	if refused != "" && refused == h.token {
		h.token = h.refreshed
	}
	return h.token, h.token != "", nil
}

func (h *ownerHost) AskOwnerMeetingGrant(_ context.Context, done func()) (string, error) {
	h.gmu.Lock()
	defer h.gmu.Unlock()
	h.asks++
	h.waiting = append(h.waiting, done)
	return testOwnerLink, nil
}

// tap is the owner confirming the authorization page: the grant is in and the meetings waiting are told.
func (h *ownerHost) tap(token string) {
	h.gmu.Lock()
	h.token = token
	waiting := h.waiting
	h.waiting = nil
	h.gmu.Unlock()
	for _, done := range waiting {
		go done()
	}
}

func (h *ownerHost) asked() int {
	h.gmu.Lock()
	defer h.gmu.Unlock()
	return h.asks
}

func (h *ownerHost) allLogs() string {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	return strings.Join(h.logs, "\n")
}

// startOwnerMeeting starts a meeting on feishu whose meeting_audio extension is ext, with the owner's grant host.
func startOwnerMeeting(t *testing.T, feishu *identityFeishu, ext *refusingExtension, capPort recordingwire.Capture, opened chan *fakeCaptureFeed, token string, tune func(*Service)) (*Service, *ownerHost, *fakeCaptureFeed, context.Context) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	host := &ownerHost{fakeHost: &fakeHost{
		t: t, runCtx: ctx, client: feishu.client(), ownerOpenID: "ou_owner", botOpenID: "ou_bot_self",
		enabled: true, cap: capPort, dialAudio: ext.dial, prefAtt: recordingwire.AttendanceParticipant,
	}, token: token}
	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	tune(svc)
	svc.Start(ctx)
	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID: "evt_owner", MeetingNo: "123123123", CallID: "call_owner", Topic: "Weekly Sync",
		InviterOpenID: "ou_owner", InviterName: "Alex",
	})
	return svc, host, <-opened, ctx
}

func endOwnerMeeting(t *testing.T, svc *Service, feishu *identityFeishu, ctx context.Context) {
	t.Helper()
	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}
}

// noSecretsLogged fails when a log line holds the owner's token, an endpoint URL or the authorization link.
func noSecretsLogged(t *testing.T, logs string) {
	t.Helper()
	for _, secret := range []string{testUserToken, "refreshed-secret", "ticket=", "wss://", testOwnerLink, "UC-SECRET"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("logs leaked %q:\n%s", secret, logs)
		}
	}
}

// Rule 1: the app is refused (121005) and the owner's token holds: the endpoint is asked as the owner at once, the
// audio comes, nothing is sent to the owner and Persona is never marked listen-only. The log says which identity
// was refused and which got it, never the token or the URL.
func TestRealtimeRefusedAppUsesOwnerTokenSilently(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	var tokens []string
	feishu.asUser = func(_ int, token string) string {
		feishu.mu.Lock()
		tokens = append(tokens, token)
		feishu.mu.Unlock()
		return testUserURL
	}
	ext := newRefusingExtension(t)
	capPort := newFakeCapturePort(true)
	svc, host, feed, ctx := startOwnerMeeting(t, feishu, ext, capPort, capPort.lastFeedOpened, testUserToken,
		func(s *Service) { s.SetRealtimeRefusal(-1, time.Hour) })

	waitUntil(t, "audio as the owner", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return len(feed.audio) > 0 && feed.canSpeak
	})
	feishu.mu.Lock()
	gotTokens := slices.Clone(tokens)
	feishu.mu.Unlock()
	if !slices.Equal(gotTokens, []string{testUserToken}) {
		t.Fatalf("user tokens sent = %v, want the owner's once", gotTokens)
	}
	if got := feed.speakReasons(); len(got) != 0 {
		t.Fatalf("the feed was told %v; the owner's identity got the audio", got)
	}
	if cards, asks := feishu.ownerCards(), host.asked(); len(cards) != 0 || asks != 0 {
		t.Fatalf("owner cards %d, authorization asks %d; want none for a valid token", len(cards), asks)
	}
	endOwnerMeeting(t, svc, feishu, ctx)
	logs := host.allLogs()
	if !strings.Contains(logs, "identity=app category=permission_denied code=121005") ||
		!strings.Contains(logs, "realtime endpoint granted meeting_id="+feishu.joinMeetingID) || !strings.Contains(logs, "identity=user") {
		t.Fatalf("logs do not say the app was refused and the owner's identity got it:\n%s", logs)
	}
	noSecretsLogged(t, logs)
}

// A token Feishu refuses as a token is refreshed silently and tried once more.
func TestRealtimeOwnerTokenRefusedIsRefreshed(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	feishu.gone = testUserToken
	feishu.asUser = func(_ int, token string) string { return testUserURL }
	ext := newRefusingExtension(t)
	capPort := newFakeCapturePort(true)
	svc, host, feed, ctx := startOwnerMeeting(t, feishu, ext, capPort, capPort.lastFeedOpened, testUserToken,
		func(s *Service) { s.SetRealtimeRefusal(-1, time.Hour) })
	host.gmu.Lock()
	host.refreshed = "refreshed-secret"
	host.gmu.Unlock()

	waitUntil(t, "audio with the refreshed token", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return len(feed.audio) > 0
	})
	if cards := feishu.ownerCards(); len(cards) != 0 {
		t.Fatalf("a refreshable token sent the owner %d cards", len(cards))
	}
	endOwnerMeeting(t, svc, feishu, ctx)
	noSecretsLogged(t, host.allLogs())
}

// Rules 2 and 3: without a grant to use (never given, or its refresh refused) the owner gets one card with the
// authorization link; the app's identity goes on probing meanwhile and no second card comes, from this session or a
// second one of the same meeting; once the owner taps, the running meeting asks again at once, as the owner, and the
// audio comes without inviting the bot again.
func TestRealtimeRefusedAsksOwnerOnceAndConnectsAfterTap(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	feishu.asUser = func(_ int, token string) string {
		if token == testUserToken {
			return testUserURL
		}
		return ""
	}
	ext := newRefusingExtension(t)
	capPort := newFakeCapturePort(true)
	// Two quick probes as the app, then a wait far longer than the test: only the owner's tap can bring the audio.
	svc, host, feed, ctx := startOwnerMeeting(t, feishu, ext, capPort, capPort.lastFeedOpened, "",
		func(s *Service) { s.SetRealtimeRefusal(-1, 100*time.Millisecond, 100*time.Millisecond, time.Hour) })

	waitUntil(t, "the owner's card", func() bool { return len(feishu.ownerCards()) == 1 })
	waitUntil(t, "three refused attempts as the app", func() bool { return len(ext.endTimes()) >= 3 })
	cards := feishu.ownerCards()
	if len(cards) != 1 || host.asked() != 1 {
		t.Fatalf("owner cards %d, authorization asks %d; want 1 and 1 across the probes", len(cards), host.asked())
	}
	if cards[0].ReceiveID != "ou_owner" || !strings.Contains(cards[0].Content, testOwnerLink) {
		t.Fatalf("the card does not take the owner to the authorization: %+v", cards[0])
	}
	if n := feishu.appCalls.Load(); n < 3 {
		t.Fatalf("app identity asked %d times before the tap, want it to go on probing", n)
	}
	if got := feed.speakReasons(); !slices.Equal(got, []recordingwire.SpeakUnavailable{recordingwire.SpeakRealtimeRefused}) {
		t.Fatalf("feed reasons before the tap = %v, want realtime_refused (running on captions)", got)
	}
	// A second session of the same meeting (a re-invite) does not ask again.
	if sess := svc.findSession(feishu.joinMeetingID, "123123123"); sess != nil {
		sess.askOwnerOnce(ctx, feishu.joinMeetingID, sess.recordingID)
	}
	if host.asked() != 1 {
		t.Fatalf("authorization asks = %d after a second try in the same meeting, want 1", host.asked())
	}

	feishu.fakeFeishuServer.mu.Lock()
	joins := len(feishu.joinCalls)
	feishu.fakeFeishuServer.mu.Unlock()
	tapped := time.Now()
	host.tap(testUserToken)
	waitUntil(t, "audio as the owner after the tap", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return len(feed.audio) > 0 && feed.canSpeak
	})
	if waited := time.Since(tapped); waited > 3*time.Second {
		t.Fatalf("the meeting took %s to ask again after the tap", waited)
	}
	if got := feed.speakReasons(); !slices.Equal(got, []recordingwire.SpeakUnavailable{recordingwire.SpeakRealtimeRefused, ""}) {
		t.Fatalf("feed reasons after the tap = %v, want the refusal cleared", got)
	}
	feishu.fakeFeishuServer.mu.Lock()
	rejoined := len(feishu.joinCalls) != joins
	feishu.fakeFeishuServer.mu.Unlock()
	if rejoined {
		t.Fatal("the bot joined the meeting again to connect")
	}
	if len(feishu.ownerCards()) != 1 {
		t.Fatal("a second card went out")
	}
	endOwnerMeeting(t, svc, feishu, ctx)
	logs := host.allLogs()
	if !strings.Contains(logs, "asked the owner to authorize realtime audio") || !strings.Contains(logs, "identity=user") {
		t.Fatalf("logs do not show the ask and the owner's identity:\n%s", logs)
	}
	noSecretsLogged(t, logs)
}

// askingCapture is the fake capture port that also answers heard questions (the recording module's AskHeard).
type askingCapture struct {
	*fakeCapturePort
	mu    sync.Mutex
	asked []float64
	ids   []string
}

func (c *askingCapture) AskHeard(_ context.Context, _ string, askID string, at float64) (recordingwire.LiveAsk, error) {
	c.mu.Lock()
	c.asked = append(c.asked, at)
	c.ids = append(c.ids, askID)
	c.mu.Unlock()
	return recordingwire.LiveAsk{ID: askID, State: "answered", Answer: "We agreed to ship on Friday."}, nil
}

func (c *askingCapture) asks() []float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

// Rule 4: neither identity gets the live audio, so the meeting runs on Feishu's captions; a caption that calls
// Persona by name is asked about in the meeting's conversation (a heard question at the caption's end), and the
// answer reaches the owner in Feishu. A caption that only contains the letters ("personal") is not a call.
func TestBothRefusedCaptionsAskTheMeetingConversation(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	feishu.asUser = func(int, string) string { return "" } // the owner is refused too
	joinedAt := time.Now()
	line := func(id, speaker, text string, at time.Duration) map[string]any {
		return map[string]any{
			"speaker":       map[string]any{"user_name": speaker, "id": "ou_" + strings.ToLower(speaker)},
			"text":          text,
			"sentence_id":   id,
			"start_time_ms": fmt.Sprintf("%d", joinedAt.Add(at).UnixMilli()),
			"end_time_ms":   fmt.Sprintf("%d", joinedAt.Add(at+2*time.Second).UnixMilli()),
		}
	}
	var onCaptions, served atomic.Bool
	feishu.eventPageFn = func(int, string) map[string]any {
		events := []any{}
		// Captions once the meeting runs on captions, as they would come while it does.
		if onCaptions.Load() && served.CompareAndSwap(false, true) {
			events = append(events, map[string]any{
				"event_type": "transcript_received",
				"payload": map[string]any{"transcript_received_items": []any{
					line("c1", "Sam", "That is a personal matter, let's move on.", 3*time.Second),
					line("c2", "Sam", "Persona, what did we decide about the launch?", 6*time.Second),
				}},
			})
		}
		return map[string]any{"code": 0, "data": map[string]any{"events": events, "has_more": false}}
	}
	ext := newRefusingExtension(t)
	base := newFakeCapturePort(true)
	capPort := &askingCapture{fakeCapturePort: base}
	svc, host, feed, ctx := startOwnerMeeting(t, feishu, ext, capPort, base.lastFeedOpened, testUserToken,
		func(s *Service) { s.SetRealtimeRefusal(-1, time.Hour) })

	waitUntil(t, "running on captions", func() bool {
		return slices.Contains(feed.speakReasons(), recordingwire.SpeakRealtimeRefused)
	})
	onCaptions.Store(true)
	waitUntil(t, "the addressed caption asked about", func() bool { return len(capPort.asks()) == 1 })
	waitUntil(t, "the answer sent to the owner", func() bool { return len(feishu.textsTo("ou_owner")) == 1 })
	if at := capPort.asks()[0]; at < 7 || at > 9 {
		t.Fatalf("heard question at %.1f s, want the addressed caption's end (about 8 s)", at)
	}
	msg := feishu.textsTo("ou_owner")[0]
	if !strings.Contains(msg, "Persona, what did we decide about the launch?") || !strings.Contains(msg, "We agreed to ship on Friday.") ||
		!strings.Contains(msg, "Sam") {
		t.Fatalf("the owner's message = %q", msg)
	}
	if n := feishu.userCalls.Load(); n == 0 {
		t.Fatal("the owner's identity was never tried")
	}
	if cards := feishu.ownerCards(); len(cards) != 0 {
		t.Fatalf("a granted owner whose identity is refused too got %d authorization cards", len(cards))
	}
	endOwnerMeeting(t, svc, feishu, ctx)
	if n := len(capPort.asks()); n != 1 {
		t.Fatalf("captions asked about = %d, want only the one that called Persona", n)
	}
	logs := host.allLogs()
	if !strings.Contains(logs, "identity=user category=permission_denied code=121005") {
		t.Fatalf("logs do not say the owner's identity was refused too:\n%s", logs)
	}
	noSecretsLogged(t, logs)
}

// A listener meeting on captions takes no questions from them: Persona stays silent as the role says.
func TestCaptionsAskOnlyAsParticipant(t *testing.T) {
	svc := NewService(&fakeHost{t: t, enabled: true})
	capPort := &askingCapture{fakeCapturePort: newFakeCapturePort(true)}
	sess := newSession(svc, nil, capPort, "123123123", "m_listen", "Weekly Sync")
	sess.clock = newCaptionClock(time.Now())
	sess.attendance = recordingwire.AttendanceListener
	sess.setSpeakUnavailable(recordingwire.SpeakRealtimeRefused)
	sess.captions = append(sess.captions, captionEntry{sentenceID: "c1", speaker: "Sam", text: "Persona, are you there?", seenAt: time.Now()})
	sess.askAddressedCaptions(t.Context())
	if n := len(capPort.asks()); n != 0 {
		t.Fatalf("a listener asked %d questions from captions", n)
	}
	if sess.heard.checked != 1 {
		t.Fatalf("captions looked at = %d, want 1 (marked, so a later turn to participant never answers them)", sess.heard.checked)
	}
}

// What calls Persona by name, and what only contains the letters.
func TestAddressesPersona(t *testing.T) {
	names := []string{"Persona", "小助手"}
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"Persona, what's next?", true},
		{"hey persona can you check", true},
		{"PERSONA?", true},
		{"那 Persona 你怎么看", true},
		{"Persona你怎么看", true},
		{"小助手，帮我记一下", true},
		{"That's a personal matter", false},
		{"personas and markets", false},
		{"no name here", false},
	} {
		if got := addressesPersona(tc.text, names); got != tc.want {
			t.Errorf("addressesPersona(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
	if id := captionAskID("rec", "s1"); id != captionAskID("rec", "s1") || len(id) != 36 || id[14] != '4' {
		t.Fatalf("caption ask id %q is not a stable UUID", id)
	}
}
