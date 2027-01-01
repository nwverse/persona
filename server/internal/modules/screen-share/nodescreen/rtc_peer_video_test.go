package nodescreen

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

type rtcVideoTestBridge struct {
	*rtcTestBridge
	vmu        sync.Mutex
	videoSinks map[rtcPeerKey]map[uint64]func(screenport.PreviewVideoFrame)
	nextVideo  uint64
}

func newRTCVideoTestBridge(keys ...rtcPeerKey) *rtcVideoTestBridge {
	return &rtcVideoTestBridge{
		rtcTestBridge: newRTCTestBridge(keys...),
		videoSinks:    map[rtcPeerKey]map[uint64]func(screenport.PreviewVideoFrame){},
	}
}

func (b *rtcVideoTestBridge) BindPreviewVideoFrameSink(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, deliver func(screenport.PreviewVideoFrame)) (func(), error) {
	if deliver == nil {
		return nil, errors.New("preview video frame sink is required")
	}
	if !b.HasPreviewTab(session, tab) {
		return nil, errors.New("preview tab is not active")
	}
	key := rtcPeerKey{session: session, tab: tab}
	b.vmu.Lock()
	b.nextVideo++
	id := b.nextVideo
	if b.videoSinks[key] == nil {
		b.videoSinks[key] = map[uint64]func(screenport.PreviewVideoFrame){}
	}
	b.videoSinks[key][id] = deliver
	b.vmu.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			b.vmu.Lock()
			if current := b.videoSinks[key]; current != nil {
				delete(current, id)
				if len(current) == 0 {
					delete(b.videoSinks, key)
				}
			}
			b.vmu.Unlock()
		})
	}
	return release, nil
}

func (b *rtcVideoTestBridge) deliverVideoFrame(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, frame screenport.PreviewVideoFrame) int {
	key := rtcPeerKey{session: session, tab: tab}
	b.vmu.Lock()
	current := b.videoSinks[key]
	sinks := make([]func(screenport.PreviewVideoFrame), 0, len(current))
	for _, sink := range current {
		sinks = append(sinks, sink)
	}
	b.vmu.Unlock()
	for _, sink := range sinks {
		sink(frame)
	}
	return len(sinks)
}

func (b *rtcVideoTestBridge) videoBoundCount() int {
	b.vmu.Lock()
	defer b.vmu.Unlock()
	n := 0
	for _, sinks := range b.videoSinks {
		n += len(sinks)
	}
	return n
}

func newRTCVideoTestService(keys ...rtcPeerKey) (*Service, *rtcVideoTestBridge) {
	bridge := newRTCVideoTestBridge(keys...)
	return New(rtcTestHost{bridge: bridge}), bridge
}

func rtcTestVideoOfferSDP(t *testing.T) string {
	t.Helper()
	api, err := defaultRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	sdp := offer.SDP
	if local := pc.LocalDescription(); local != nil && local.SDP != "" {
		sdp = local.SDP
	}
	if !rtcOfferAcceptsVideo(sdp) {
		t.Fatalf("test offer SDP does not accept video:\n%s", sdp)
	}
	return sdp
}

func rtcVideoTestSelector(encoder rtcVideoEncoder, kind string) rtcVideoSelector {
	return func(context.Context, rtcVideoConfig) rtcVideoEncoderSelection {
		return rtcVideoEncoderSelection{
			Kind: kind,
			Start: func(context.Context) (rtcVideoEncoder, error) {
				return encoder, nil
			},
		}
	}
}

func rtcVideoOffer(session, tab string, epoch uint64, sdp string) nodeproto.PreviewRTCSignal {
	return nodeproto.PreviewRTCSignal{
		Version: nodeproto.PreviewRTCSignalVersion, Kind: nodeproto.PreviewRTCSignalOffer,
		Session: nodeproto.PreviewSessionID(session), Tab: nodeproto.PreviewTabID(tab),
		Epoch: epoch, Generation: 1, SDP: sdp,
	}
}

func TestRTCPeerVideoOfferFallsBackToCDPWhenEncoderUnavailable(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	svc, bridge := newRTCVideoTestService(key)
	defer svc.EndAll()
	calls := 0
	svc.rtcSelectVideo = func(context.Context, rtcVideoConfig) rtcVideoEncoderSelection {
		calls++
		return rtcVideoEncoderSelection{Kind: rtcVideoEncoderCDP}
	}
	sdp := rtcTestVideoOfferSDP(t)
	res, err := svc.Signal(context.Background(), rtcVideoOffer("v1", "tab-1", 1, sdp))
	if err != nil {
		t.Fatalf("offer signal: %v", err)
	}
	if !res.Accepted || res.State != nodeproto.PreviewRTCStateDegradedCDP ||
		res.Transport != nodeproto.PreviewRTCTransportCDP ||
		res.Fallback != nodeproto.PreviewRTCFallbackUnsupported || res.AnswerSDP != "" {
		t.Fatalf("offer without encoder = %+v, want degraded cdp/unsupported without answer", res)
	}
	if calls != 1 {
		t.Fatalf("selector calls = %d, want 1", calls)
	}
	if bridge.videoBoundCount() != 0 {
		t.Fatalf("video sink bound %d times without encoder", bridge.videoBoundCount())
	}
	res, err = svc.Signal(context.Background(), rtcVideoOffer("v1", "tab-1", 2, sdp))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateDegradedCDP ||
		res.Transport != nodeproto.PreviewRTCTransportCDP || res.AnswerSDP != "" {
		t.Fatalf("offer after CDP fallback = %+v, %v, want one-way degraded cdp", res, err)
	}
	if calls != 1 {
		t.Fatalf("selector calls after fallback = %d, want 1", calls)
	}
}

func TestRTCPeerVideoOfferDegradesWhenEncoderStartFails(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	svc, bridge := newRTCVideoTestService(key)
	defer svc.EndAll()
	svc.rtcSelectVideo = func(context.Context, rtcVideoConfig) rtcVideoEncoderSelection {
		return rtcVideoEncoderSelection{
			Kind: rtcVideoEncoderLibX264,
			Start: func(context.Context) (rtcVideoEncoder, error) {
				return nil, errors.New("spawn failed")
			},
		}
	}
	res, err := svc.Signal(context.Background(), rtcVideoOffer("v1", "tab-1", 1, rtcTestVideoOfferSDP(t)))
	if err != nil {
		t.Fatalf("offer signal: %v", err)
	}
	if !res.Accepted || res.State != nodeproto.PreviewRTCStateDegradedCDP ||
		res.Transport != nodeproto.PreviewRTCTransportCDP ||
		res.Fallback != nodeproto.PreviewRTCFallbackError || res.AnswerSDP != "" {
		t.Fatalf("offer with failing encoder start = %+v, want degraded cdp/error without answer", res)
	}
	if bridge.videoBoundCount() != 0 {
		t.Fatalf("video sink bound %d times after failed start", bridge.videoBoundCount())
	}
}

func TestRTCPeerVideoOfferStartsEncoderAndFailureFallsBackToCDP(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	svc, bridge := newRTCVideoTestService(key)
	defer svc.EndAll()
	encoder := newFakeRTCVideoEncoder()
	svc.rtcSelectVideo = rtcVideoTestSelector(encoder, rtcVideoEncoderLibX264)
	sdp := rtcTestVideoOfferSDP(t)
	res, err := svc.Signal(context.Background(), rtcVideoOffer("v1", "tab-1", 1, sdp))
	if err != nil {
		t.Fatalf("offer signal: %v", err)
	}
	if !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting || res.AnswerSDP == "" {
		t.Fatalf("video offer result = %+v, want connecting with an answer", res)
	}
	if !strings.Contains(res.AnswerSDP, "m=video") || !strings.Contains(strings.ToUpper(res.AnswerSDP), "H264") {
		t.Fatalf("answer SDP lacks H.264 video media:\n%s", res.AnswerSDP)
	}
	if bridge.videoBoundCount() != 1 {
		t.Fatalf("video sink bindings = %d, want 1", bridge.videoBoundCount())
	}
	peer := rtcPeerForTest(t, svc, key)
	if peer == nil || peer.currentVideo() == nil {
		t.Fatal("peer did not attach a video track")
	}
	if got := bridge.deliverVideoFrame("v1", "tab-1", screenport.PreviewVideoFrame{JPEG: []byte{0xff, 0xd8, 0xff, 0xd9}, Width: 640, Height: 480}); got != 1 {
		t.Fatalf("delivered frame to %d sinks, want 1", got)
	}
	eventually(t, "encoder receives the delivered preview frame", func() bool {
		return len(encoder.written()) == 1
	})

	// An encoder that exits unexpectedly degrades the peer one-way to CDP and releases the video track.
	encoder.stop(errors.New("encoder process died"))
	eventually(t, "encoder failure degrades to degraded_cdp/error", func() bool {
		snap, ok := rtcPeerSnapshotForTest(svc, key)
		return ok && snap.State == nodeproto.PreviewRTCStateDegradedCDP &&
			snap.Reason == string(nodeproto.PreviewRTCFallbackError)
	})
	eventually(t, "video sink released after fallback", func() bool {
		return bridge.videoBoundCount() == 0
	})
	if encoder.closed.Load() == 0 {
		t.Fatal("failed video encoder was not closed")
	}
	res, err = svc.Signal(context.Background(), rtcVideoOffer("v1", "tab-1", 2, sdp))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateDegradedCDP ||
		res.Transport != nodeproto.PreviewRTCTransportCDP || res.AnswerSDP != "" {
		t.Fatalf("offer after encoder failure = %+v, %v, want one-way degraded cdp", res, err)
	}
}

func TestRTCPeerVideoTeardownOnTabCloseAndEndAll(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	svc, bridge := newRTCVideoTestService(key)
	encoder := newFakeRTCVideoEncoder()
	svc.rtcSelectVideo = rtcVideoTestSelector(encoder, rtcVideoEncoderLibX264)
	sdp := rtcTestVideoOfferSDP(t)
	res, err := svc.Signal(context.Background(), rtcVideoOffer("v1", "tab-1", 1, sdp))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting {
		t.Fatalf("offer = %+v, %v", res, err)
	}
	peer := rtcPeerForTest(t, svc, key)
	bridge.closeTab("v1", "tab-1")
	if peer != nil {
		select {
		case <-peer.done:
		case <-time.After(3 * time.Second):
			t.Fatal("tab close did not stop the peer actor")
		}
	}
	if encoder.closed.Load() != 1 {
		t.Fatalf("tab close closed encoder %d times, want 1", encoder.closed.Load())
	}
	if bridge.videoBoundCount() != 0 {
		t.Fatalf("tab close left %d video sink bindings", bridge.videoBoundCount())
	}
	svc.EndAll()

	key2 := rtcPeerKey{session: "v2", tab: "tab-1"}
	svc2, bridge2 := newRTCVideoTestService(key2)
	encoder2 := newFakeRTCVideoEncoder()
	svc2.rtcSelectVideo = rtcVideoTestSelector(encoder2, rtcVideoEncoderLibX264)
	res, err = svc2.Signal(context.Background(), rtcVideoOffer("v2", "tab-1", 1, sdp))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting {
		t.Fatalf("second offer = %+v, %v", res, err)
	}
	svc2.EndAll()
	if encoder2.closed.Load() != 1 {
		t.Fatalf("EndAll closed encoder %d times, want 1", encoder2.closed.Load())
	}
	if bridge2.videoBoundCount() != 0 || svc2.rtcManager().peerCount() != 0 {
		t.Fatalf("EndAll left %d video sinks and %d peers", bridge2.videoBoundCount(), svc2.rtcManager().peerCount())
	}
}

func TestRTCPeerVideoLoopbackSendsH264Packets(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	svc, bridge := newRTCVideoTestService(key)
	defer svc.EndAll()
	encoder := newFakeRTCVideoEncoder()
	svc.rtcSelectVideo = rtcVideoTestSelector(encoder, rtcVideoEncoderLibX264)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	api, err := defaultRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	client, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	clientCandidates := make(chan webrtc.ICECandidateInit, 64)
	client.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		select {
		case clientCandidates <- c.ToJSON():
		default:
		}
	})
	if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	gotTrack := make(chan *webrtc.TrackRemote, 1)
	client.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		select {
		case gotTrack <- track:
		default:
		}
	})
	offer, err := client.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Signal(ctx, nodeproto.PreviewRTCSignal{
		Version: nodeproto.PreviewRTCSignalVersion, Kind: nodeproto.PreviewRTCSignalOffer,
		Session: "v1", Tab: "tab-1", Epoch: 1, Generation: 1, SDP: offer.SDP,
	})
	if err != nil {
		t.Fatalf("offer signal: %v", err)
	}
	if !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting || res.AnswerSDP == "" {
		t.Fatalf("offer result = %+v", res)
	}
	if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: res.AnswerSDP}); err != nil {
		t.Fatalf("set remote answer: %v", err)
	}
	for _, c := range res.Candidates {
		if err := client.AddICECandidate(candidateInit(c)); err != nil {
			t.Fatalf("add node candidate: %v", err)
		}
	}
	stopTrickle := make(chan struct{})
	trickleDone := make(chan struct{})
	go func() {
		defer close(trickleDone)
		var generation uint64 = 1
		for {
			select {
			case <-stopTrickle:
				return
			case init := <-clientCandidates:
				generation++
				_, _ = svc.Signal(ctx, nodeproto.PreviewRTCSignal{
					Version: nodeproto.PreviewRTCSignalVersion, Kind: nodeproto.PreviewRTCSignalCandidate,
					Session: "v1", Tab: "tab-1", Epoch: 1, Generation: generation,
					Candidate: rtcTestCandidateFromValue(candidateFromInit(init)),
				})
			}
		}
	}()
	defer func() {
		close(stopTrickle)
		<-trickleDone
	}()

	waitWithin(t, 5*time.Second, "node peer connected", func() bool {
		snap, ok := rtcPeerSnapshotForTest(svc, key)
		return ok && snap.State == nodeproto.PreviewRTCStateWebRTC
	})
	if got := bridge.deliverVideoFrame("v1", "tab-1", screenport.PreviewVideoFrame{JPEG: []byte{0xff, 0xd8, 0xff, 0xd9}, Width: 640, Height: 480}); got != 1 {
		t.Fatalf("delivered frame to %d sinks, want 1", got)
	}
	eventually(t, "encoder received the loopback frame", func() bool {
		return len(encoder.written()) == 1
	})
	annexB := []byte{
		0, 0, 0, 1, 0x67, 0x42, 0xe0, 0x1f,
		0, 0, 0, 1, 0x68, 0xce,
		0, 0, 0, 1, 0x65, 0x88, 0x84,
	}
	encoder.samples <- rtcVideoSample{Data: annexB, Duration: 33 * time.Millisecond}

	// Pion fires OnTrack on the first received RTP packet, so wait for it after the encoder emits a sample.
	var remote *webrtc.TrackRemote
	select {
	case remote = <-gotTrack:
	case <-time.After(10 * time.Second):
		snap, _ := rtcPeerSnapshotForTest(svc, key)
		t.Fatalf("client never received the node's video track; snapshot=%+v", snap)
	}
	if remote.Kind() != webrtc.RTPCodecTypeVideo || remote.Codec().MimeType != webrtc.MimeTypeH264 {
		t.Fatalf("remote track = %s/%s, want video/H264", remote.Kind(), remote.Codec().MimeType)
	}
	packetCh := make(chan []byte, 1)
	errCh := make(chan error, 1)
	go func() {
		for {
			packet, _, err := remote.ReadRTP()
			if err != nil {
				errCh <- err
				return
			}
			if len(packet.Payload) > 0 {
				packetCh <- packet.Payload
				return
			}
		}
	}()
	select {
	case payload := <-packetCh:
		if len(payload) == 0 {
			t.Fatal("empty H.264 RTP payload")
		}
	case err := <-errCh:
		t.Fatalf("read RTP: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("no H.264 RTP packet arrived")
	}
}

func TestRTCPeerVideoConcurrentStartStopEndAll(t *testing.T) {
	keys := []rtcPeerKey{
		{session: "s1", tab: "tab-1"},
		{session: "s2", tab: "tab-1"},
		{session: "s3", tab: "tab-1"},
		{session: "s4", tab: "tab-1"},
	}
	svc, bridge := newRTCVideoTestService(keys...)
	sdp := rtcTestVideoOfferSDP(t)
	var mu sync.Mutex
	var encoders []*fakeRTCVideoEncoder
	svc.rtcSelectVideo = func(context.Context, rtcVideoConfig) rtcVideoEncoderSelection {
		return rtcVideoEncoderSelection{
			Kind: rtcVideoEncoderLibX264,
			Start: func(context.Context) (rtcVideoEncoder, error) {
				encoder := newFakeRTCVideoEncoder()
				mu.Lock()
				encoders = append(encoders, encoder)
				mu.Unlock()
				return encoder, nil
			},
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, key := range keys {
		wg.Add(1)
		go func(i int, key rtcPeerKey) {
			defer wg.Done()
			for epoch := 1; epoch <= 4; epoch++ {
				_, _ = svc.Signal(ctx, rtcVideoOffer(string(key.session), string(key.tab), uint64(epoch), sdp))
			}
		}(i, key)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 4; i++ {
			svc.EndAll()
			time.Sleep(time.Millisecond) // sleep-ok: keeps EndAll calls interleaved with concurrent signaling
		}
	}()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent signaling, start, stop and EndAll deadlocked")
	}
	svc.EndAll()
	eventually(t, "every created encoder was closed", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, encoder := range encoders {
			if encoder.closed.Load() == 0 {
				return false
			}
		}
		return true
	})
	if bridge.videoBoundCount() != 0 {
		t.Fatalf("EndAll left %d video sink bindings", bridge.videoBoundCount())
	}
	if peers := svc.rtcManager().peerCount(); peers != 0 {
		t.Fatalf("EndAll left %d peers", peers)
	}
}
