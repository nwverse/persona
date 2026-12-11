package voice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Time to first audio with a serial speech endpoint that answers whole pieces, on fake time (testing/synctest): the
// endpoint is an in-process http.RoundTripper, so a 30-second reply runs in an instant and every number is exact.

// serialTTS synthesizes one request at a time: each costs fixed plus perAudio times its audio, and the audio (perUnit
// per speech unit, a steady tone at 24 kHz) comes back whole once done, or in three parts as they are synthesized
// with stream set.
type serialTTS struct {
	fixed    time.Duration
	perAudio float64 // synthesis seconds per second of audio
	perUnit  time.Duration
	stream   bool

	mu        sync.Mutex
	busyUntil time.Time
	requests  []serialTTSRequest
}

// serialTTSRequest is one request: its text and when the endpoint started and finished it.
type serialTTSRequest struct {
	text        string
	start, done time.Time
}

func (s *serialTTS) RoundTrip(req *http.Request) (*http.Response, error) {
	var in struct {
		Input string `json:"input"`
	}
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
		return nil, err
	}
	audio := time.Duration(ttsSpeechUnits(in.Input)) * s.perUnit
	synth := s.fixed + time.Duration(float64(audio)*s.perAudio)
	s.mu.Lock()
	start := time.Now()
	if s.busyUntil.After(start) {
		start = s.busyUntil
	}
	s.busyUntil = start.Add(synth) // the endpoint finishes a piece even if the caller gives up
	s.requests = append(s.requests, serialTTSRequest{text: in.Input, start: start, done: s.busyUntil})
	s.mu.Unlock()

	pcm := make([]byte, int(audio.Seconds()*24000)*2)
	for i := 0; i+1 < len(pcm); i += 2 {
		pcm[i] = 0xe8 // a steady tone (1000)
		pcm[i+1] = 0x03
	}
	header := http.Header{"Content-Type": {"audio/L16; rate=24000; channels=1"}}
	wait := func(until time.Time) error {
		timer := time.NewTimer(time.Until(until))
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-req.Context().Done():
			return req.Context().Err()
		}
	}
	if !s.stream {
		if err := wait(start.Add(synth)); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(pcm)), Request: req}, nil
	}
	if err := wait(start.Add(s.fixed + (synth-s.fixed)/3)); err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() {
		third := len(pcm) / 6 * 2
		for part := 1; part <= 3; part++ {
			if part > 1 {
				if err := wait(start.Add(s.fixed + (synth-s.fixed)*time.Duration(part)/3)); err != nil {
					pw.CloseWithError(err)
					return
				}
			}
			lo, hi := (part-1)*third, part*third
			if part == 3 {
				hi = len(pcm)
			}
			if _, err := pw.Write(pcm[lo:hi]); err != nil {
				return
			}
		}
		pw.Close()
	}()
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: pr, Request: req}, nil
}

func (s *serialTTS) take() []serialTTSRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.requests
	s.requests = nil
	return r
}

// ttsTurnRun is one spoken turn on fake time.
type ttsTurnRun struct {
	start     time.Time   // the reply's first text
	frames    []time.Time // when each 20 ms frame was sent to the phone
	requests  []serialTTSRequest
	logs      []string
	cancelled bool
	doneAt    time.Time // when the bridge said the turn was over
}

// firstAudio is the wait from the reply's first text to its first frame.
func (r ttsTurnRun) firstAudio() time.Duration {
	if len(r.frames) == 0 {
		return -1
	}
	return r.frames[0].Sub(r.start)
}

// stalled sums the time playback ran dry after it started (the phone plays each frame as it comes, in real time).
func (r ttsTurnRun) stalled() time.Duration {
	_, stalls := ttsPlayout(r.start, r.frames, 0)
	var sum time.Duration
	for _, s := range stalls {
		sum += s
	}
	return sum
}

func (r ttsTurnRun) pieces() []string {
	out := make([]string, len(r.requests))
	for i, q := range r.requests {
		out[i] = q.text
	}
	return out
}

// ttsSim drives one bridge against s on fake time. Call it inside synctest.Test.
type ttsSim struct {
	t      *testing.T
	s      *serialTTS
	b      *ttsBridge
	mu     sync.Mutex
	frames []time.Time
	logs   []string
	done   chan ttsDoneEvent
}

func newTTSSim(t *testing.T, s *serialTTS, cfg ttsBridgeConfig) *ttsSim {
	sim := &ttsSim{t: t, s: s, done: make(chan ttsDoneEvent, 4)}
	cfg.client = newTTSClient(ttsClientConfig{speechURL: "http://tts.invalid/v1/audio/speech", httpClient: &http.Client{Transport: s}})
	cfg.outputRate = 24000
	cfg.onFrame = func(uint64, []byte) {
		sim.mu.Lock()
		sim.frames = append(sim.frames, time.Now())
		sim.mu.Unlock()
	}
	cfg.onDone = func(gen uint64, cancelled bool, err error) {
		sim.done <- ttsDoneEvent{gen: gen, cancelled: cancelled, err: err}
	}
	cfg.logf = func(format string, args ...any) {
		sim.mu.Lock()
		sim.logs = append(sim.logs, fmt.Sprintf(format, args...))
		sim.mu.Unlock()
	}
	sim.b = newTTSBridge(cfg)
	t.Cleanup(sim.b.Close)
	return sim
}

// speak streams text into a new turn, three characters every 40 ms as a model writes it, and waits for the turn to
// finish. cancelAt, when set, cancels the turn that long after its first text (a barge-in).
func (sim *ttsSim) speak(text string, cancelAt time.Duration) ttsTurnRun {
	sim.t.Helper()
	sim.mu.Lock()
	sim.frames, sim.logs = nil, nil
	sim.mu.Unlock()
	sim.s.take()
	run := ttsTurnRun{start: time.Now()}
	gen := sim.b.StartTurn("voice-a")
	if cancelAt > 0 {
		go func() {
			time.Sleep(cancelAt) // sleep-ok: fake time in a synctest bubble, the user barging in
			sim.b.Cancel()
		}()
	}
	runes := []rune(text)
	for i := 0; i < len(runes); i += 3 {
		if i > 0 {
			time.Sleep(40 * time.Millisecond) // sleep-ok: fake time in a synctest bubble, the model writing
		}
		sim.b.Feed(gen, string(runes[i:min(i+3, len(runes))]))
	}
	sim.b.EndText(gen)
	var ev ttsDoneEvent
	select {
	case ev = <-sim.done:
		run.doneAt = time.Now()
	case <-time.After(5 * time.Minute):
		sim.t.Fatal("the turn never finished")
	}
	synctest.Wait() // the turn's requests have wound down
	sim.mu.Lock()
	run.frames, run.logs = slices.Clone(sim.frames), slices.Clone(sim.logs)
	sim.mu.Unlock()
	run.requests = sim.s.take()
	run.cancelled = ev.cancelled
	return run
}

const (
	ttsSimShortReply = "好的，我已经把会议纪要发到群里了。" // 17 characters
	ttsSimLongReply  = "好的，我查了一下。明天上午十点有一个产品评审会，在三楼的大会议室，大概开一个小时。" +
		"下午两点你约了客户的电话，对方会先发一份报价单过来。晚上没有别的安排，如果你想加一段健身的时间，我可以帮你放在七点到八点。" // 102 characters
	ttsSimWarmUp = "这是这次通话里前面的一段回答。它让桥测出这个语音的速度：每次请求的固定开销，和每秒音频要合成多久。" +
		"后面的回答从第一段起就按测到的速度预缓冲。"
)

// TestTTSFirstAudioSimulation reports, for the measured shape of a self-hosted voice (about 0.27 s of audio per
// Chinese character, 0.1 s per request, whole pieces, one at a time), how long a short and a long reply wait for
// their first audio and whether playback then stalls. The call has spoken one reply before, so the voice's speed is
// known. It asserts only that every reply is spoken whole and plays without stalls; the table is in the log.
func TestTTSFirstAudioSimulation(t *testing.T) {
	type row struct {
		reply    string
		perAudio float64
		first    time.Duration
		stalled  time.Duration
		pieces   []string
	}
	var rows []row
	for _, perAudio := range []float64{0.5, 0.6, 1.2} {
		for _, reply := range []string{ttsSimShortReply, ttsSimLongReply} {
			synctest.Test(t, func(t *testing.T) {
				s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: perAudio, perUnit: 270 * time.Millisecond}
				sim := newTTSSim(t, s, ttsBridgeConfig{})
				sim.speak(ttsSimWarmUp, 0)
				run := sim.speak(reply, 0)
				if run.cancelled || len(run.frames) == 0 {
					t.Fatalf("%.1f s/s: the reply was not spoken: %+v", perAudio, run)
				}
				if got := strings.Join(run.pieces(), ""); got != reply {
					t.Fatalf("%.1f s/s: spoken %q, want %q", perAudio, got, reply)
				}
				if st := run.stalled(); st > 0 {
					t.Errorf("%.1f s/s, %d characters: playback stalled %v after it started; pieces %q, log %q", perAudio, len([]rune(reply)), st, run.pieces(), run.logs)
				}
				rows = append(rows, row{reply: reply, perAudio: perAudio, first: run.firstAudio(), stalled: run.stalled(), pieces: run.pieces()})
			})
		}
	}
	for _, r := range rows {
		units := make([]int, len(r.pieces))
		for i, p := range r.pieces {
			units[i] = ttsSpeechUnits(p)
		}
		t.Logf("%3d characters, %.1f s per audio second: first audio %5dms, stalled %dms, piece units %v", len([]rune(r.reply)), r.perAudio, r.first.Milliseconds(), r.stalled.Milliseconds(), units)
	}
}

// pieceUnits weighs each piece of a run.
func pieceUnits(pieces []string) []int {
	units := make([]int, len(pieces))
	for i, p := range pieces {
		units[i] = ttsSpeechUnits(p)
	}
	return units
}

// chunkLikeSim cuts text as a turn's chunker would, fed three characters at a time as ttsSim.speak feeds it.
func chunkLikeSim(text string, whole bool) []string {
	c := newTTSChunker(defaultTTSChunkerConfig())
	c.whole = whole
	var out []string
	runes := []rune(text)
	for i := 0; i < len(runes); i += 3 {
		out = append(out, c.Push(string(runes[i:min(i+3, len(runes))]))...)
	}
	return append(out, c.Flush()...)
}

// TestTTSHoldIsJudgedAgainWhileTheNextPieceSynthesizes reproduces the pre-roll cliff: the first piece has arrived and
// is held because the second, still synthesizing, would not quite arrive before playback reaches it. The endpoint
// answers whole pieces, so no audio comes until the second piece is done; a hold judged again only when audio
// arrives lasted exactly the second piece's synthesis time. Judged again on a timer, it ends as soon as the second
// piece is predicted to arrive in time, well before it is done, and playback still never runs dry.
func TestTTSHoldIsJudgedAgainWhileTheNextPieceSynthesizes(t *testing.T) {
	// Two pieces, cut the same for an endpoint that answers whole pieces and one that streams: 7 then 14 units.
	const reply = "好的，我查了一下。明天上午十点有一个产品评审会。"
	for _, perAudio := range []float64{0.5, 0.6, 1.2} {
		t.Run(fmt.Sprintf("%.1f s per audio second", perAudio), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: perAudio, perUnit: 270 * time.Millisecond}
				sim := newTTSSim(t, s, ttsBridgeConfig{})
				sim.speak(ttsSimWarmUp, 0)
				run := sim.speak(reply, 0)
				if got := pieceUnits(run.pieces()); !slices.Equal(got, []int{7, 14}) {
					t.Fatalf("pieces %q (%v units), want 7 and 14 units", run.pieces(), got)
				}
				if len(run.frames) == 0 {
					t.Fatal("nothing was spoken")
				}
				first, second := run.requests[0], run.requests[1]
				hold := run.frames[0].Sub(first.done)
				secondSynth := second.done.Sub(second.start)
				t.Logf("%.1f s/s: the first piece arrived after %v and was held %v; the second synthesized in %v", perAudio, first.done.Sub(run.start), hold, secondSynth)
				if hold <= 0 {
					t.Fatalf("held %v: the first piece should be held while the second synthesizes", hold)
				}
				if hold > secondSynth-500*time.Millisecond {
					t.Fatalf("held %v, the second piece synthesized in %v: the hold lasted until the second piece arrived", hold, secondSynth)
				}
				if st := run.stalled(); st > 0 {
					t.Fatalf("playback ran dry for %v after a hold of %v; log %q", st, hold, run.logs)
				}
			})
		})
	}
}

// TestTTSBargeInDuringAHold: the user speaking while the first piece is held (the hold being judged again on its timer)
// ends the turn at once: no held audio is played, the bridge does not wait for the piece in flight, and the next turn
// speaks as usual.
func TestTTSBargeInDuringAHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: 0.6, perUnit: 270 * time.Millisecond}
		sim := newTTSSim(t, s, ttsBridgeConfig{})
		sim.speak(ttsSimWarmUp, 0)
		// The long reply's first piece arrives after about 1.3 s and is held until about 5.4 s.
		const bargeIn = 2 * time.Second
		run := sim.speak(ttsSimLongReply, bargeIn)
		if !run.cancelled {
			t.Fatal("the turn was not cancelled")
		}
		if len(run.requests) < 2 || !run.requests[0].done.Before(run.start.Add(bargeIn)) {
			t.Fatalf("requests %+v: the first piece should have arrived before the barge-in", run.requests)
		}
		if len(run.frames) != 0 {
			t.Fatalf("%d frames played: the held audio must be dropped", len(run.frames))
		}
		if got := run.doneAt.Sub(run.start); got != bargeIn {
			t.Fatalf("the turn ended %v after its start, want at the barge-in (%v)", got, bargeIn)
		}
		if !run.doneAt.Before(run.requests[1].done) {
			t.Fatal("the bridge waited for the piece in flight")
		}
		next := sim.speak(ttsSimShortReply, 0)
		if next.cancelled || len(next.frames) == 0 || strings.Join(next.pieces(), "") != ttsSimShortReply {
			t.Fatalf("the next turn after the barge-in: %+v", next)
		}
	})
}

// TestTTSHoldBudgetWithRecheck: judging the hold again on a timer never lets it run past the turn's budget. An
// endpoint slower than real time would need a far longer hold; the held audio plays exactly when the budget runs out,
// and the turn's line says so.
func TestTTSHoldBudgetWithRecheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 3 * time.Second // more than the first piece's audio, so time, not held audio, binds
		s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: 1.2, perUnit: 270 * time.Millisecond}
		sim := newTTSSim(t, s, ttsBridgeConfig{maxPreroll: budget})
		sim.speak(ttsSimWarmUp, 0)
		run := sim.speak(ttsSimLongReply, 0)
		if run.cancelled || strings.Join(run.pieces(), "") != ttsSimLongReply {
			t.Fatalf("the reply was not spoken whole: %+v", run)
		}
		if hold := run.frames[0].Sub(run.requests[0].done); hold != budget {
			t.Fatalf("held %v after the first piece arrived, want exactly the %v budget", hold, budget)
		}
		if held := heldMS(t, run.logs); len(held) != 1 || held[0] != int(budget.Milliseconds()) {
			t.Fatalf("log %q: want one turn line holding %v", run.logs, budget)
		}
		if !strings.Contains(strings.Join(run.logs, "\n"), "(pre-roll budget used up)") {
			t.Fatalf("log %q: the budget running out is not reported", run.logs)
		}
	})
}

// TestTTSPieceShapeFollowsTheEndpoint: once a voice is measured to answer whole pieces, its replies start with the
// smaller first piece; a voice that streams audio within a piece keeps today's pieces; a new call that knows the
// voice from an earlier one starts with the right shape from its first reply.
func TestTTSPieceShapeFollowsTheEndpoint(t *testing.T) {
	for _, stream := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			clearTTSSpeeds(t)
			s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: 0.5, perUnit: 270 * time.Millisecond, stream: stream}
			first := newTTSSim(t, s, ttsBridgeConfig{sharedSpeed: true})
			if got, want := first.speak(ttsSimLongReply, 0).pieces(), chunkLikeSim(ttsSimLongReply, false); !slices.Equal(got, want) {
				t.Fatalf("stream %v: nothing measured yet: pieces %q, want today's %q", stream, got, want)
			}
			want := chunkLikeSim(ttsSimLongReply, !stream)
			if got := first.speak(ttsSimLongReply, 0).pieces(); !slices.Equal(got, want) {
				t.Fatalf("stream %v: measured: pieces %q, want %q", stream, got, want)
			}
			next := newTTSSim(t, s, ttsBridgeConfig{sharedSpeed: true})
			if got := next.speak(ttsSimLongReply, 0).pieces(); !slices.Equal(got, want) {
				t.Fatalf("stream %v: a new call's first reply: pieces %q, want %q", stream, got, want)
			}
			if stream && slices.Equal(want, chunkLikeSim(ttsSimLongReply, true)) {
				t.Fatal("the two shapes cut this reply the same: the test shows nothing")
			}
		})
	}
}

func TestTTSSynthStatsAnswersWhole(t *testing.T) {
	var none ttsSynthStats
	if none.answersWhole() {
		t.Fatal("nothing measured counts as whole pieces")
	}
	var whole, streamed ttsSynthStats
	for _, sec := range []time.Duration{2 * time.Second, 4 * time.Second} {
		whole.add(sec, sec/2, sec/2, 10)    // the first audio at the end
		streamed.add(sec, sec/2, sec/6, 10) // the first audio a third of the way through
	}
	if !whole.answersWhole() || streamed.answersWhole() {
		t.Fatalf("whole %v, streamed %v", whole.answersWhole(), streamed.answersWhole())
	}
}
