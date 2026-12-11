package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"
)

// publishedPacket records one PublishDataPacket call with its decoded SDK options.
type publishedPacket struct {
	pkt      *livekit.DataPacket
	reliable bool
	dest     []string
	optTopic string
}

// readPublishOptions executes lksdk.DataPublishOption closures against a fresh options struct so tests verify the
// actual Reliable, DestinationIdentities and Topic flags passed to LocalParticipant.PublishDataPacket.
func readPublishOptions(opts []lksdk.DataPublishOption) (reliable bool, dest []string, topic string) {
	if len(opts) == 0 {
		return false, nil, ""
	}
	optType := reflect.TypeOf(opts[0]).In(0).Elem()
	v := reflect.New(optType)
	for _, opt := range opts {
		reflect.ValueOf(opt).Call([]reflect.Value{v})
	}
	elem := v.Elem()
	if rel, _ := elem.FieldByName("Reliable").Interface().(*bool); rel != nil {
		reliable = *rel
	}
	if d, _ := elem.FieldByName("DestinationIdentities").Interface().([]string); d != nil {
		dest = slices.Clone(d)
	}
	topic, _ = elem.FieldByName("Topic").Interface().(string)
	return reliable, dest, topic
}

// warmupPublisher is a fake dataPublisher that records packets and can block a chosen send until released or closed.
type warmupPublisher struct {
	mu           sync.Mutex
	pkts         []publishedPacket
	attempts     atomic.Int32
	blockAt      int // 1-based send to hold; 0 disables blocking
	entered      chan struct{}
	enteredOnce  sync.Once
	release      chan struct{}
	releaseErr   error
	disconnected <-chan struct{}
}

func newWarmupPublisher(blockAt int, disconnected <-chan struct{}) *warmupPublisher {
	return &warmupPublisher{
		blockAt:      blockAt,
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
		disconnected: disconnected,
	}
}

func (p *warmupPublisher) PublishDataPacket(pck lksdk.DataPacket, opts ...lksdk.DataPublishOption) error {
	n := int(p.attempts.Add(1))
	if p.blockAt > 0 && n == p.blockAt {
		p.enteredOnce.Do(func() { close(p.entered) })
		select {
		case <-p.release:
			if p.releaseErr != nil {
				return p.releaseErr
			}
		case <-p.disconnected:
			return errors.New("room closed")
		}
	}
	reliable, dest, optTopic := readPublishOptions(opts)
	cloned := proto.Clone(pck.ToProto()).(*livekit.DataPacket)
	p.mu.Lock()
	p.pkts = append(p.pkts, publishedPacket{pkt: cloned, reliable: reliable, dest: dest, optTopic: optTopic})
	p.mu.Unlock()
	return nil
}

func (p *warmupPublisher) packets() []publishedPacket {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.pkts)
}

// fakeLKRoom replaces *lksdk.Room in dialLiveKitAvatar tests.
type fakeLKRoom struct {
	link         *lkLink
	pub          *warmupPublisher
	rpc          *fakeRPC
	joinFn       func(ctx context.Context, url, token string) error
	disconnected chan struct{}
	discOnce     sync.Once
}

func newFakeLKRoom(l *lkLink, blockAt int, joinFn func(context.Context, string, string) error) *fakeLKRoom {
	disc := make(chan struct{})
	return &fakeLKRoom{
		link:         l,
		pub:          newWarmupPublisher(blockAt, disc),
		rpc:          &fakeRPC{params: make(chan lksdk.PerformRpcParams, 4), answer: make(chan error, 4)},
		joinFn:       joinFn,
		disconnected: disc,
	}
}

func (r *fakeLKRoom) join(ctx context.Context, url, token string) error {
	if r.joinFn != nil {
		return r.joinFn(ctx, url, token)
	}
	return nil
}

func (r *fakeLKRoom) publisher() dataPublisher            { return r.pub }
func (r *fakeLKRoom) caller() rpcCaller                   { return r.rpc }
func (r *fakeLKRoom) requestKeyframe(string, webrtc.SSRC) {}
func (r *fakeLKRoom) disconnect()                         { r.discOnce.Do(func() { close(r.disconnected) }) }

func startFakeDialectServer(t *testing.T, onStart func(w http.ResponseWriter, r *http.Request)) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /launch", func(w http.ResponseWriter, r *http.Request) {
		if onStart != nil {
			onStart(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"session_id": "sess-1"})
	})
	mux.HandleFunc("DELETE /launch/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/launch"
}

func testAvatarEndpoint(launchURL string) AvatarEndpoint {
	return AvatarEndpoint{
		url:       launchURL,
		dialect:   AvatarDialectGeneric,
		roomURL:   "wss://rooms.example.com",
		apiKey:    "lk-key",
		apiSecret: "lk-secret",
		maxSide:   720,
		fps:       25,
	}
}

func waitWarmupDone(t *testing.T, l *lkLink) {
	t.Helper()
	ch := l.warmupFinished()
	if ch == nil {
		t.Fatal("warm-up goroutine was not started")
	}
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("warm-up goroutine did not exit")
	}
}

// Post-join warm-up starts only once both the room join and the dialect's start have returned, survives the dial
// context's cancel, sends avatarWarmupBytes as reliable UserPackets of at most 15 000 bytes on persona.warmup
// (never lk.*) to the avatar identity only, and leaves reply streaming unchanged.
func TestAvatarWarmupPackets(t *testing.T) {
	startEntered := make(chan struct{})
	releaseStart := make(chan struct{})
	joinDone := make(chan struct{})
	var room *fakeLKRoom

	setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
	setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
		room = newFakeLKRoom(l, 0, func(context.Context, string, string) error {
			close(joinDone)
			return nil
		})
		return room
	})
	launchURL := startFakeDialectServer(t, func(w http.ResponseWriter, _ *http.Request) {
		close(startEntered)
		<-releaseStart
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"session_id": "sess-1"})
	})

	type dialRes struct {
		link avatarLink
		err  error
	}
	dialCtx, dialCancel := context.WithCancel(context.Background())
	resCh := make(chan dialRes, 1)
	go func() {
		link, err := dialLiveKitAvatar(dialCtx, testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf)
		resCh <- dialRes{link, err}
	}()

	// Both join and dialect start are running; join has returned while dialect start is still held.
	<-joinDone
	<-startEntered
	if got := room.pub.attempts.Load(); got != 0 {
		t.Fatalf("%d warm-up packets sent before dialect start returned", got)
	}
	close(releaseStart)

	var res dialRes
	select {
	case res = <-resCh:
	case <-time.After(5 * time.Second):
		t.Fatal("dialLiveKitAvatar did not return")
	}
	// Cancel the dial context immediately, as avatarBeginLocked and TestAvatarRealSessionE2E do.
	dialCancel()
	if res.err != nil {
		t.Fatalf("dialLiveKitAvatar: %v", res.err)
	}
	l := res.link.(*lkLink)
	defer l.close()

	waitWarmupDone(t, l)

	pkts := room.pub.packets()
	wantPackets := (avatarWarmupBytes + avatarWarmupChunk - 1) / avatarWarmupChunk
	if len(pkts) != wantPackets {
		t.Fatalf("sent %d warm-up packets, want %d", len(pkts), wantPackets)
	}
	total := 0
	for i, p := range pkts {
		if !p.reliable {
			t.Fatalf("packet %d was not reliable", i)
		}
		if !slices.Equal(p.dest, []string{l.avatar}) {
			t.Fatalf("packet %d destination %v, want [%s]", i, p.dest, l.avatar)
		}
		u := p.pkt.GetUser()
		if u == nil {
			t.Fatalf("packet %d is %T, want UserPacket", i, p.pkt.Value)
		}
		topic := u.GetTopic()
		if p.optTopic != "" {
			topic = p.optTopic
		}
		if topic != avatarWarmupTopic || strings.HasPrefix(topic, "lk.") {
			t.Fatalf("packet %d topic %q, want %q (not lk.*)", i, topic, avatarWarmupTopic)
		}
		n := len(u.GetPayload())
		if n == 0 || n > avatarWarmupChunk {
			t.Fatalf("packet %d size %d, want 1..%d", i, n, avatarWarmupChunk)
		}
		total += n
	}
	if total != avatarWarmupBytes {
		t.Fatalf("sent %d warm-up bytes, want %d", total, avatarWarmupBytes)
	}

	// Reply streaming still sends lk.audio_stream header, chunk, trailer to the exact same avatar identity.
	beforeStream := len(pkts)
	st, err := l.openStream(24000)
	if err != nil {
		t.Fatalf("openStream: %v", err)
	}
	if err := st.write(taggedPCM(480, 9)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := st.close(); err != nil {
		t.Fatalf("close stream: %v", err)
	}
	streamPkts := room.pub.packets()[beforeStream:]
	if len(streamPkts) != 3 {
		t.Fatalf("reply stream sent %d packets, want 3 (header, chunk, trailer)", len(streamPkts))
	}
	if streamPkts[0].pkt.GetStreamHeader().GetTopic() != lkAudioTopic ||
		streamPkts[1].pkt.GetStreamChunk() == nil ||
		streamPkts[2].pkt.GetStreamTrailer() == nil {
		t.Fatalf("unexpected reply stream packet types: %+v", streamPkts)
	}
	for i, sp := range streamPkts {
		if !sp.reliable || !slices.Equal(sp.dest, []string{l.avatar}) {
			t.Fatalf("reply stream packet %d reliable=%v dest=%v, want reliable [%s]", i, sp.reliable, sp.dest, l.avatar)
		}
	}
}

// dialLiveKitAvatar returns without waiting while the first warm-up PublishDataPacket blocks (as the SDK does while
// connecting its publisher PeerConnection).
func TestAvatarWarmupDoesNotBlockDial(t *testing.T) {
	var room *fakeLKRoom
	setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
	setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
		room = newFakeLKRoom(l, 1, nil)
		return room
	})
	launchURL := startFakeDialectServer(t, nil)

	link, err := dialLiveKitAvatar(context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf)
	if err != nil {
		t.Fatalf("dialLiveKitAvatar: %v", err)
	}
	l := link.(*lkLink)
	defer l.close()

	// dial returned already; confirm the warm-up goroutine is blocked in its first send.
	select {
	case <-room.pub.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("warm-up goroutine never began its first send")
	}
	if got := len(room.pub.packets()); got != 0 {
		t.Fatalf("%d packets finished while the first send was blocked", got)
	}

	close(room.pub.release)
	waitWarmupDone(t, l)

	total := 0
	for _, p := range room.pub.packets() {
		total += len(p.pkt.GetUser().GetPayload())
	}
	if total != avatarWarmupBytes {
		t.Fatalf("sent %d warm-up bytes after release, want %d", total, avatarWarmupBytes)
	}
}

// Closing or disconnecting mid-warm-up ends the warm-up goroutine promptly without leaking it and without logging an
// error when the send fails because the room closed.
func TestAvatarWarmupStopsOnCloseWithoutLogging(t *testing.T) {
	t.Run("close aborts blocked send", func(t *testing.T) {
		var room *fakeLKRoom
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			room = newFakeLKRoom(l, 3, nil)
			return room
		})
		launchURL := startFakeDialectServer(t, nil)

		var mu sync.Mutex
		var logs []string
		logf := func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		}

		link, err := dialLiveKitAvatar(context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, logf)
		if err != nil {
			t.Fatalf("dialLiveKitAvatar: %v", err)
		}
		l := link.(*lkLink)

		select {
		case <-room.pub.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("warm-up never reached packet 3")
		}

		// Closing disconnects the fake room, making the blocked send return an error.
		l.close()
		waitWarmupDone(t, l)

		if got := room.pub.attempts.Load(); got != 3 {
			t.Fatalf("attempted %d sends, want 3 (stopped on close)", got)
		}
		if got := len(room.pub.packets()); got != 2 {
			t.Fatalf("delivered %d packets before close, want 2", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(logs) != 0 {
			t.Fatalf("unexpected log lines on closed-room warm-up failure: %v", logs)
		}
	})

	t.Run("close stops before next packet after in-flight send returns nil", func(t *testing.T) {
		var room *fakeLKRoom
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			room = newFakeLKRoom(l, 3, nil)
			return room
		})
		launchURL := startFakeDialectServer(t, nil)

		link, err := dialLiveKitAvatar(context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf)
		if err != nil {
			t.Fatalf("dialLiveKitAvatar: %v", err)
		}
		l := link.(*lkLink)

		select {
		case <-room.pub.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("warm-up never reached packet 3")
		}

		// Stop the session before releasing packet 3 with nil: packet 4 must never be sent.
		l.stopWarmup()
		close(room.pub.release)
		waitWarmupDone(t, l)
		l.close()

		if got := room.pub.attempts.Load(); got != 3 {
			t.Fatalf("attempted %d sends, want 3 (stopped before packet 4)", got)
		}
		if got := len(room.pub.packets()); got != 3 {
			t.Fatalf("delivered %d packets, want 3", got)
		}
	})

	t.Run("room disconnect callback stops warm-up", func(t *testing.T) {
		var room *fakeLKRoom
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			room = newFakeLKRoom(l, 2, nil)
			return room
		})
		launchURL := startFakeDialectServer(t, nil)

		gone := make(chan string, 1)
		link, err := dialLiveKitAvatar(context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{
			gone: func(why string) { gone <- why },
		}, t.Logf)
		if err != nil {
			t.Fatalf("dialLiveKitAvatar: %v", err)
		}
		l := link.(*lkLink)
		defer l.close()

		select {
		case <-room.pub.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("warm-up never reached packet 2")
		}

		l.callback().OnDisconnected()
		close(room.pub.release)
		waitWarmupDone(t, l)

		if got := room.pub.attempts.Load(); got != 2 {
			t.Fatalf("attempted %d sends after disconnect, want 2", got)
		}
		select {
		case <-gone:
		case <-time.After(5 * time.Second):
			t.Fatal("ev.gone was not called")
		}
	})
}

// Failed or cancelled dials never start the warm-up goroutine.
func TestAvatarWarmupNotStartedOnDialFailure(t *testing.T) {
	t.Run("join fails", func(t *testing.T) {
		var room *fakeLKRoom
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			room = newFakeLKRoom(l, 0, func(context.Context, string, string) error {
				return errors.New("join refused")
			})
			return room
		})
		launchURL := startFakeDialectServer(t, nil)

		link, err := dialLiveKitAvatar(context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf)
		if err == nil || link != nil {
			t.Fatalf("got (%v, %v), want error", link, err)
		}
		if got := room.pub.attempts.Load(); got != 0 {
			t.Fatalf("%d warm-up attempts on failed join", got)
		}
		if room.link.warmupFinished() != nil {
			t.Fatal("warm-up goroutine started on failed join")
		}
	})

	t.Run("dialect start fails", func(t *testing.T) {
		var room *fakeLKRoom
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			room = newFakeLKRoom(l, 0, nil)
			return room
		})
		launchURL := startFakeDialectServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})

		link, err := dialLiveKitAvatar(context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf)
		if err == nil || link != nil {
			t.Fatalf("got (%v, %v), want error", link, err)
		}
		if got := room.pub.attempts.Load(); got != 0 {
			t.Fatalf("%d warm-up attempts on failed dialect start", got)
		}
		if room.link.warmupFinished() != nil {
			t.Fatal("warm-up goroutine started on failed dialect start")
		}
	})

	t.Run("dial context cancelled before return", func(t *testing.T) {
		var room *fakeLKRoom
		ctx, cancel := context.WithCancel(context.Background())
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			room = newFakeLKRoom(l, 0, func(context.Context, string, string) error {
				cancel()
				return nil
			})
			return room
		})
		launchURL := startFakeDialectServer(t, nil)

		link, err := dialLiveKitAvatar(ctx, testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf)
		if err == nil || link != nil {
			t.Fatalf("got (%v, %v), want error", link, err)
		}
		if got := room.pub.attempts.Load(); got != 0 {
			t.Fatalf("%d warm-up attempts on cancelled dial", got)
		}
		if room.link.warmupFinished() != nil {
			t.Fatal("warm-up goroutine started on cancelled dial")
		}
	})
}

// Through a full voice call (Plugin + avatarStage using dialLiveKitAvatar), hanging up, pausing (hold) or failing
// (no first video) mid-warm-up closes the room and ends the warm-up goroutine without leaking it or logging an error.
func TestAvatarWarmupStopsWhenCallClosesOrPauses(t *testing.T) {
	setupCall := func(t *testing.T) (*avatarCall, *fakeLKRoom, *lkLink, *logCapture) {
		t.Helper()
		launchURL := startFakeDialectServer(t, nil)
		roomCh := make(chan *fakeLKRoom, 2)
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			r := newFakeLKRoom(l, 2, nil)
			roomCh <- r
			return r
		})

		ttsSrv := newMockTTSServer(t, `{"voices":["af_heart"]}`, func(w http.ResponseWriter, _ *http.Request, _ ttsSpeechRequest) {
			w.Header().Set("Content-Type", "audio/pcm")
			w.Header().Set("X-Audio-Sample-Rate", "24000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(taggedPCM(480*10, 4242))
		})
		conns := make(chan *websocket.Conn, 4)
		up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
			if f["type"] == "session.start" {
				u.send(c, map[string]any{"type": "session.started", "session": map[string]any{"output_modalities": []string{"text"}}})
				conns <- c
			}
		})
		hub := agentHub(t)
		pl := ttsPlugin(t, up, ttsSrv, hub.server(t), func(c *Config) {
			c.Providers[0].ID = "rt-avatar"
			withAvatar(c)
			c.AvatarURL = launchURL
		})
		logs := captureLog(t, pl)

		a := dialApp(t, pl, boundStart("a1", avatarStartMore))
		ac := &avatarCall{t: t, a: a, up: up, pl: pl, tts: ttsSrv, conns: conns}
		select {
		case ac.conn = <-conns:
		case <-time.After(10 * time.Second):
			t.Fatal("no upstream session")
		}
		var room *fakeLKRoom
		select {
		case room = <-roomCh:
		case <-time.After(5 * time.Second):
			t.Fatal("dialLiveKitAvatar never created a room")
		}
		select {
		case <-room.pub.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("warm-up never reached packet 2")
		}
		c := ac.conv()
		waitFor(t, "avatar stage finished dialing", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.av != nil && !c.av.dialing
		})
		return ac, room, room.link, logs
	}

	assertNoWarmupLog := func(t *testing.T, logs *logCapture) {
		t.Helper()
		for _, line := range logs.lines() {
			if strings.Contains(strings.ToLower(line), "warmup") || strings.Contains(line, "room closed") {
				t.Fatalf("unexpected warm-up error log: %s", line)
			}
		}
	}

	t.Run("call hung up", func(t *testing.T) {
		ac, room, link, logs := setupCall(t)
		_ = ac.a.c.Close(websocket.StatusNormalClosure, "")
		waitWarmupDone(t, link)
		if got := len(room.pub.packets()); got != 1 {
			t.Fatalf("delivered %d warm-up packets before hang-up, want 1", got)
		}
		assertNoWarmupLog(t, logs)
	})

	t.Run("call paused", func(t *testing.T) {
		ac, room, link, logs := setupCall(t)
		ac.a.send(map[string]any{"type": "hold", "on": true})
		for {
			if f := ac.frame(); f["type"] == "avatar" {
				if f["state"] != avatarOff || f["reason"] != avatarPaused {
					t.Fatalf("got %v, want avatar off paused", f)
				}
				break
			}
		}
		waitWarmupDone(t, link)
		if got := len(room.pub.packets()); got != 1 {
			t.Fatalf("delivered %d warm-up packets before pause, want 1", got)
		}
		assertNoWarmupLog(t, logs)
	})

	t.Run("avatar failed with no video", func(t *testing.T) {
		setVar(t, &avatarFirstVideoMost, 200*time.Millisecond)
		ac, room, link, logs := setupCall(t)
		for {
			if f := ac.frame(); f["type"] == "avatar" {
				if f["state"] != avatarOff || f["reason"] != avatarNoVideo {
					t.Fatalf("got %v, want avatar off no_video", f)
				}
				break
			}
		}
		waitWarmupDone(t, link)
		if got := len(room.pub.packets()); got != 1 {
			t.Fatalf("delivered %d warm-up packets before no_video, want 1", got)
		}
		assertNoWarmupLog(t, logs)
	})
}
