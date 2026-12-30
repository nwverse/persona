package channelpace

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// A turn that ended without words says why, when the conversation says; otherwise the plain line as before.
func TestEmptyAnswerSaysWhyItStopped(t *testing.T) {
	if got := EmptyAnswer("zh-Hans", "API 错误：overloaded"); got != "这一轮没有文字回答就停了：API 错误：overloaded" {
		t.Fatalf("with a reason: %q", got)
	}
	if got := EmptyAnswer("zh-Hans", " "); got != "（这一轮没有文字回答）" {
		t.Fatalf("without: %q", got)
	}
	if got := EmptyAnswer("en", "已中断"); !strings.Contains(got, "stopped without a text answer: 已中断") {
		t.Fatalf("en: %q", got)
	}
}

func TestReadTurnOrLiveRules(t *testing.T) {
	type page struct {
		Items     []proto.Item `json:"items"`
		MoreAfter bool         `json:"more_after"`
		ToSeq     int          `json:"to_seq"`
		History   string       `json:"history"`
	}
	for _, tc := range []struct {
		name      string
		offline   bool
		head      bool
		msgIDs    []string
		cached    []proto.Item
		live      []proto.Item
		liveErr   error
		wantLive  int
		wantFound bool
		wantAns   string
		wantErr   bool
	}{
		{
			name:   "live fallback finds exact msgID",
			msgIDs: []string{"m1"},
			live: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "probe", ClientMsgID: "m1"},
				{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "live reply"},
			},
			wantLive:  1,
			wantFound: true,
			wantAns:   "live reply",
		},
		{
			name:   "live fallback ignores probe without exact msgID",
			msgIDs: []string{"m1"},
			live: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "probe", ClientMsgID: "other"},
				{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "wrong reply"},
			},
			wantLive: 1,
		},
		{
			name:    "offline skips live read",
			offline: true,
			msgIDs:  []string{"m1"},
			live: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "probe", ClientMsgID: "m1"},
				{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "live reply"},
			},
		},
		{
			name:   "head run skips live read",
			head:   true,
			msgIDs: []string{"m1"},
		},
		{
			name:    "transient live error returned",
			msgIDs:  []string{"m1"},
			liveErr: errors.New("boom"),
			wantLive: 1,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			liveCalls := 0
			tr := NewTranscript(func(ctx context.Context, _ string, method string, _ any, out any) error {
				if method != assistantwire.DeviceSessionItems {
					return nil
				}
				var p page
				if histguard.LiveRead(ctx) {
					liveCalls++
					if tc.liveErr != nil {
						return tc.liveErr
					}
					p.Items = tc.live
				} else {
					p.Items = tc.cached
				}
				if n := len(p.Items); n > 0 {
					p.ToSeq = p.Items[n-1].Seq
				}
				b, _ := json.Marshal(p)
				return json.Unmarshal(b, out)
			}, "m", "s")
			r := &channel.Run{MsgIDs: tc.msgIDs, Probe: "probe", Head: tc.head}
			rd, err := tr.ReadTurnOrLive(t.Context(), r, tc.offline)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if liveCalls != tc.wantLive || rd.Found != tc.wantFound || rd.Answer != tc.wantAns {
				t.Fatalf("liveCalls=%d rd=%+v", liveCalls, rd)
			}
		})
	}
}
