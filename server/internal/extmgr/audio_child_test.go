package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/recordinghost/audioport"
)

func audioChildPCM(from, n int64) []byte {
	b := make([]byte, n*2)
	for i := int64(0); i < n; i++ {
		b[i*2] = byte(from + i)
		b[i*2+1] = byte((from + i) >> 8)
	}
	return b
}

type audioChildResult struct {
	OK    bool       `json:"ok"`
	Err   string     `json:"err,omitempty"`
	Mode  string     `json:"mode"`
	Spans [][2]int64 `json:"spans,omitempty"`
	Next  int64      `json:"next,omitempty"`
	EOF   bool       `json:"eof,omitempty"`
}

// serveAudioClientForTest is the PERSONA_TEST_PLUGIN=audioclient child: it
// drives the real audioport.Client over the granted Unix socket.
func serveAudioClientForTest() {
	resultPath := os.Getenv("AUDIO_RESULT")
	mode := os.Getenv("AUDIO_MODE")
	writeResult := func(r audioChildResult) {
		if resultPath != "" {
			b, _ := json.MarshalIndent(r, "", "  ")
			_ = os.WriteFile(resultPath, b, 0o600)
		}
	}
	fail := func(err error) {
		writeResult(audioChildResult{OK: false, Err: err.Error(), Mode: mode})
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	id := os.Getenv("AUDIO_ID")

	switch mode {
	case "write":
		cl, err := audioport.FromEnv()
		if err != nil {
			fail(err)
		}
		pcm := audioChildPCM
		if _, err := cl.Append(ctx, id, 0, pcm(0, 60)); err != nil {
			fail(fmt.Errorf("append1: %w", err))
		}
		if _, err := cl.Append(ctx, id, 60, pcm(60, 40)); err != nil {
			fail(fmt.Errorf("append2: %w", err))
		}
		st, err := cl.Sync(ctx, id)
		if err != nil {
			fail(fmt.Errorf("sync: %w", err))
		}
		if st.ConfirmedTo() != 100 {
			fail(fmt.Errorf("sync confirmed_to=%d", st.ConfirmedTo()))
		}
		if _, err := cl.PutRange(ctx, id, 200, pcm(200, 100)); err != nil {
			fail(fmt.Errorf("put gap segment: %w", err))
		}
		st, err = cl.PutRange(ctx, id, 100, pcm(100, 100))
		if err != nil {
			fail(fmt.Errorf("put backfill: %w", err))
		}
		if len(st.Gaps()) != 0 || len(st.Spans()) != 1 || st.Spans()[0] != [2]int64{0, 300} {
			fail(fmt.Errorf("backfill state %+v", st))
		}
		r, err := cl.ReadRange(ctx, id, 0, 600)
		if err != nil {
			fail(fmt.Errorf("read: %w", err))
		}
		if len(r.PCM()) != 600 || r.Next() != 300 {
			fail(fmt.Errorf("read meta len=%d next=%d", len(r.PCM()), r.Next()))
		}
		for i := int64(0); i < 300; i++ {
			if r.PCM()[i*2] != byte(i) || r.PCM()[i*2+1] != byte(i>>8) {
				fail(fmt.Errorf("read byte mismatch at %d", i))
			}
		}
		writeResult(audioChildResult{OK: true, Mode: mode, Spans: st.Spans(), Next: r.Next(), EOF: r.EOF()})
	case "rotate":
		// The granted (now rotated) token must be rejected; the new token works.
		old, err := audioport.FromEnv()
		if err != nil {
			fail(err)
		}
		if _, err := old.State(ctx, id); err == nil {
			fail(errors.New("rotated token still accepted"))
		} else if ae := audioport.AsError(err); ae == nil || !ae.Unauthorized() {
			fail(fmt.Errorf("rotated token error = %v, want unauthorized", err))
		}
		newCl, err := audioport.New(os.Getenv(audioport.EnvSocket), os.Getenv("AUDIO_NEW_TOKEN"))
		if err != nil {
			fail(err)
		}
		st, err := newCl.State(ctx, id)
		if err != nil {
			fail(fmt.Errorf("new token state: %w", err))
		}
		writeResult(audioChildResult{OK: true, Mode: mode, Spans: st.Spans()})
	default:
		fail(fmt.Errorf("unknown AUDIO_MODE %q", mode))
	}
}

