package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/livekit/media-sdk/jitter"
	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	protoLogger "github.com/livekit/protocol/logger"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/livekit/server-sdk-go/v2/pkg/samplebuilder"
	"github.com/livekit/server-sdk-go/v2/pkg/synchronizer"
	"github.com/pion/rtcp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

// An avatar session in a LiveKit room (docs/assistant/voice.md "Avatar"): the LiveKit avatar participant protocol over
// LiveKit's Go SDK. The extension creates the call's room, joins it as the call's agent and has the avatar service join
// it with a token of its own that publishes on the agent's behalf; it sends each reply as an lk.audio_stream byte
// stream, interrupts with the RPC lk.clear_buffer, hears lk.playback_started / lk.playback_finished, and reads the
// avatar's Opus audio and H.264 video, mapped onto one timeline by RTCP sender reports (the SDK's synchronizer).
//
// F1: the SDK's own byte stream writer (LocalParticipant.StreamBytes) waits before every chunk until the reliable data
// channel's buffered amount is at or below its low threshold, which the SDK never sets (0): every chunk waits for the
// one before it to be acknowledged (SCTP's delayed acknowledgement), and a reply's PCM reached the avatar at about 0.1x
// real time. lkStream writes the same packets (header, chunks, trailer) through LocalParticipant.PublishDataPacket,
// which sends a reliable packet exactly as the stream writer does, without that wait: a reply goes as fast as the TTS
// makes it.

// avatarRoomHold is how long a call's room and the tokens in it last: longer than a call. A room that holds only
// agents (the extension and the avatar) is closed by LiveKit once its empty timeout passes (about 5 minutes by
// default), so it is created with this one; it is deleted when the session ends, and a call that outlasts it loses
// its avatar (the voice goes on).
var avatarRoomHold = 4 * time.Hour

// The avatar participant protocol's names.
const (
	lkAudioTopic        = "lk.audio_stream"
	lkClearBuffer       = "lk.clear_buffer"
	lkPlaybackStarted   = "lk.playback_started"
	lkPlaybackFinished  = "lk.playback_finished"
	lkPublishOnBehalf   = "lk.publish_on_behalf"
	lkStreamMime        = "application/octet-stream"
	avatarRPCTimeout    = 2 * time.Second // the SDK raises it to its own floor (8 s)
	avatarCloseMost     = 5 * time.Second
	avatarVideoMaxLate  = 256 // packets the video's sample builder waits for a late one
	avatarVideoPTSKept  = 64  // RTP timestamps whose pts is kept until their access unit is complete
	avatarTrackAudio    = "avatar_audio"
	avatarTrackVideo    = "avatar_video"
	avatarRoomPrefix    = "persona-call-"
	avatarAgentPrefix   = "persona-voice-"
	avatarServicePrefix = "persona-avatar-"
)

// avatarHTTP sends the dialect's requests.
var avatarHTTP = &http.Client{Timeout: avatarCreateMost}

// lkQuiet is the SDK's logger: its lines would carry addresses and are not the call log's words.
var lkQuiet = protoLogger.GetDiscardLogger()

var lkQuietOnce sync.Once

// dialLiveKitAvatar opens an avatar session (avatarDialer).
func dialLiveKitAvatar(ctx context.Context, ep AvatarEndpoint, rate int, ev avatarEvents, logf func(string, ...any)) (avatarLink, error) {
	lkQuietOnce.Do(func() { lksdk.SetLogger(lkQuiet) })
	suffix := randomHex(6)
	l := &lkLink{room: avatarRoomPrefix + suffix, agent: avatarAgentPrefix + suffix, avatar: avatarServicePrefix + suffix,
		ev: ev, logf: logf, dialect: newAvatarDialect(ep, avatarHTTP), sync: synchronizer.NewSynchronizer(nil)}
	l.rooms = lksdk.NewRoomServiceClient(ep.roomAPIURL(), ep.apiKey, ep.apiSecret)
	secs := uint32(avatarRoomHold / time.Second)
	if _, err := l.rooms.CreateRoom(ctx, &livekit.CreateRoomRequest{Name: l.room, EmptyTimeout: secs, DepartureTimeout: secs}); err != nil {
		return nil, &avatarDialError{step: avatarStepRoom, err: avatarRequestError(err)}
	}
	agentToken, err1 := avatarToken(ep, l.room, l.agent, nil)
	avatarTok, err2 := avatarToken(ep, l.room, l.avatar, map[string]string{lkPublishOnBehalf: l.agent})
	if err := errors.Join(err1, err2); err != nil {
		l.deleteRoom()
		return nil, &avatarDialError{step: avatarStepRoom, err: errors.New("could not sign the room's tokens")}
	}
	l.r = lksdk.NewRoom(l.callback())
	_ = l.r.RegisterRpcMethod(lkPlaybackStarted, l.onStarted)
	_ = l.r.RegisterRpcMethod(lkPlaybackFinished, l.onFinished)
	// The join and the dialect's start go in parallel: the avatar's join waits for nothing of the extension's.
	joined := make(chan error, 1)
	go func() {
		joined <- l.r.JoinWithContextAndToken(ctx, ep.roomURL, agentToken, lksdk.WithAutoSubscribe(true), lksdk.WithLogger(lkQuiet))
	}()
	session, cerr := l.dialect.start(ctx, avatarStart{room: l.room, roomURL: ep.roomURL, token: avatarTok,
		agentIdentity: l.agent, avatarID: ep.avatarID, sampleRate: rate, maxSide: ep.maxSide, fps: ep.fps})
	l.session = session
	jerr := <-joined
	switch {
	case jerr != nil:
		l.close()
		return nil, &avatarDialError{step: avatarStepJoin, err: avatarRequestError(jerr)}
	case cerr != nil:
		l.close()
		return nil, &avatarDialError{step: avatarStepCreate, err: cerr}
	}
	return l, nil
}

// avatarToken signs a participant's token for room: kind agent, may publish, subscribe and send data, valid
// avatarRoomHold, with attrs.
func avatarToken(ep AvatarEndpoint, room, identity string, attrs map[string]string) (string, error) {
	yes := true
	t := auth.NewAccessToken(ep.apiKey, ep.apiSecret).SetIdentity(identity).SetKind(livekit.ParticipantInfo_AGENT).
		SetValidFor(avatarRoomHold).SetVideoGrant(&auth.VideoGrant{RoomJoin: true, Room: room, CanPublish: &yes,
		CanSubscribe: &yes, CanPublishData: &yes})
	if attrs != nil {
		t.SetAttributes(attrs)
	}
	return t.ToJWT()
}

// lkLink is one session (avatarLink).
type lkLink struct {
	room, agent, avatar string
	session             string // the dialect's
	ev                  avatarEvents
	logf                func(string, ...any)
	dialect             avatarDialect
	rooms               *lksdk.RoomServiceClient
	r                   *lksdk.Room
	sync                *synchronizer.Synchronizer
	mu                  sync.Mutex
	videoSSRC           webrtc.SSRC
	once                sync.Once
}

func (l *lkLink) callback() *lksdk.RoomCallback {
	return &lksdk.RoomCallback{
		ParticipantCallback: lksdk.ParticipantCallback{
			OnTrackSubscribed: func(track *webrtc.TrackRemote, pub *lksdk.RemoteTrackPublication, rp *lksdk.RemoteParticipant) {
				if rp.Identity() != l.avatar {
					return
				}
				ts := l.sync.AddTrack(track, rp.Identity())
				pub.OnRTCP(func(p rtcp.Packet) { l.sync.OnRTCP(p) })
				switch track.Kind() {
				case webrtc.RTPCodecTypeAudio:
					go l.readAudio(track, ts)
				case webrtc.RTPCodecTypeVideo:
					l.mu.Lock()
					l.videoSSRC = track.SSRC()
					l.mu.Unlock()
					go l.readVideo(track, ts)
				}
			},
		},
		OnParticipantDisconnected: func(rp *lksdk.RemoteParticipant) {
			if rp.Identity() == l.avatar {
				l.ev.gone("the avatar left the room")
			}
		},
		OnDisconnected: func() { l.ev.gone("the room's connection ended") },
	}
}

// onStarted and onFinished are the avatar's RPCs.
func (l *lkLink) onStarted(d lksdk.RpcInvocationData) (string, error) {
	if d.CallerIdentity == l.avatar {
		l.ev.started()
	}
	return "", nil
}

func (l *lkLink) onFinished(d lksdk.RpcInvocationData) (string, error) {
	if d.CallerIdentity != l.avatar {
		return "", nil
	}
	var in struct {
		Position    float64 `json:"playback_position"`
		Interrupted bool    `json:"interrupted"`
	}
	_ = json.Unmarshal([]byte(d.Payload), &in)
	l.ev.finished(time.Duration(in.Position*float64(time.Second)), in.Interrupted)
	return "", nil
}

// readAudio relays the avatar's Opus packets with their pts.
func (l *lkLink) readAudio(track *webrtc.TrackRemote, ts *synchronizer.TrackSynchronizer) {
	started := false
	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		if len(pkt.Payload) == 0 {
			continue
		}
		now := time.Now()
		if !started {
			ts.Initialize(pkt)
			started = true
		}
		pts, err := ts.GetPTS(jitter.ExtPacket{ReceivedAt: now, Packet: pkt})
		if err != nil {
			continue
		}
		l.ev.audio(pkt.Payload, pts, opusDuration(pkt.Payload))
	}
}

// readVideo assembles the avatar's H.264 into access units (the SDK's sample builder with pion's depacketizer) and
// relays each with the pts of its RTP timestamp. After a loss on the way it relays nothing until the next keyframe,
// which it asks for: the app's decoder only ever gets what it can decode.
func (l *lkLink) readVideo(track *webrtc.TrackRemote, ts *synchronizer.TrackSynchronizer) {
	sb := samplebuilder.New(avatarVideoMaxLate, &codecs.H264Packet{}, track.Codec().ClockRate)
	var params h264Params
	ptsOf := map[uint32]time.Duration{}
	var order []uint32
	started, broken := false, false
	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		now := time.Now()
		if !started {
			ts.Initialize(pkt)
			started = true
		}
		if _, ok := ptsOf[pkt.Timestamp]; !ok {
			if pts, err := ts.GetPTS(jitter.ExtPacket{ReceivedAt: now, Packet: pkt}); err == nil {
				ptsOf[pkt.Timestamp] = pts
				if order = append(order, pkt.Timestamp); len(order) > avatarVideoPTSKept {
					delete(ptsOf, order[0])
					order = order[1:]
				}
			}
		}
		sb.Push(pkt)
		for {
			s, rtpTS := sb.PopWithTimestamp()
			if s == nil {
				break
			}
			pts, ok := ptsOf[rtpTS]
			if s.PrevDroppedPackets > 0 && !broken {
				broken = true
				l.requestKeyframe()
			}
			au, key, auOK := params.accessUnit(s.Data)
			if !ok || !auOK || (broken && !key) {
				continue
			}
			broken = false
			l.ev.video(au, key, pts)
		}
	}
}

func (l *lkLink) openStream(rate int) (avatarStream, error) {
	s := &lkStream{pub: l.r.LocalParticipant, id: randomHex(16), dest: []string{l.avatar}}
	return s, s.open(rate)
}

func (l *lkLink) clearBuffer() error {
	timeout := avatarRPCTimeout
	_, err := l.r.LocalParticipant.PerformRpc(lksdk.PerformRpcParams{DestinationIdentity: l.avatar, Method: lkClearBuffer,
		ResponseTimeout: &timeout})
	return err
}

func (l *lkLink) requestKeyframe() {
	l.mu.Lock()
	ssrc := l.videoSSRC
	l.mu.Unlock()
	if ssrc == 0 {
		return
	}
	if rp := l.r.GetParticipantByIdentity(l.avatar); rp != nil {
		rp.WritePLI(ssrc)
	}
}

// close ends the session: the dialect's end, the avatar removed, the room deleted, the extension out of it.
func (l *lkLink) close() {
	l.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), avatarCloseMost)
		defer cancel()
		l.dialect.end(ctx, l.session)
		_, _ = l.rooms.RemoveParticipant(ctx, &livekit.RoomParticipantIdentity{Room: l.room, Identity: l.avatar})
		l.deleteRoomCtx(ctx)
		if l.r != nil {
			l.r.Disconnect()
		}
		l.sync.End()
	})
}

func (l *lkLink) deleteRoom() {
	ctx, cancel := context.WithTimeout(context.Background(), avatarCloseMost)
	defer cancel()
	l.deleteRoomCtx(ctx)
}

func (l *lkLink) deleteRoomCtx(ctx context.Context) {
	_, _ = l.rooms.DeleteRoom(ctx, &livekit.DeleteRoomRequest{Room: l.room})
}

// dataPublisher sends a data packet into the room: the SDK's LocalParticipant (tests put a data channel of their own
// in its place).
type dataPublisher interface {
	PublishDataPacket(pck lksdk.DataPacket, opts ...lksdk.DataPublishOption) error
}

// lkPacket is a data packet of the LiveKit protocol as the SDK's PublishDataPacket takes it.
type lkPacket struct{ p *livekit.DataPacket }

func (p lkPacket) ToProto() *livekit.DataPacket { return p.p }

// lkStream is one reply's lk.audio_stream: the header, the chunks (at most the SDK's chunk size each) and the trailer,
// each a reliable packet to the avatar only, sent without waiting (F1 above).
type lkStream struct {
	pub  dataPublisher
	id   string
	dest []string
	next uint64
}

func (s *lkStream) send(p *livekit.DataPacket) error {
	return s.pub.PublishDataPacket(lkPacket{p}, lksdk.WithDataPublishReliable(true), lksdk.WithDataPublishDestination(s.dest))
}

func (s *lkStream) open(rate int) error {
	return s.send(&livekit.DataPacket{Value: &livekit.DataPacket_StreamHeader{StreamHeader: &livekit.DataStream_Header{
		StreamId: s.id, Timestamp: time.Now().UnixMilli(), Topic: lkAudioTopic, MimeType: lkStreamMime,
		Attributes:    map[string]string{"sample_rate": strconv.Itoa(rate), "num_channels": "1"},
		ContentHeader: &livekit.DataStream_Header_ByteHeader{ByteHeader: &livekit.DataStream_ByteHeader{}},
	}}})
}

func (s *lkStream) write(pcm []byte) error {
	for len(pcm) > 0 {
		n := min(len(pcm), lksdk.STREAM_CHUNK_SIZE)
		err := s.send(&livekit.DataPacket{Value: &livekit.DataPacket_StreamChunk{StreamChunk: &livekit.DataStream_Chunk{
			StreamId: s.id, ChunkIndex: s.next, Content: pcm[:n]}}})
		if err != nil {
			return err
		}
		s.next++
		pcm = pcm[n:]
	}
	return nil
}

func (s *lkStream) close() error {
	return s.send(&livekit.DataPacket{Value: &livekit.DataPacket_StreamTrailer{StreamTrailer: &livekit.DataStream_Trailer{StreamId: s.id}}})
}
