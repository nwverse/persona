package deliverytest

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CompactStore implements the recipient-scoped event store without a database.
type CompactStore struct {
	platformtest.MemStore
	failure error
	fail    bool
	writes  int
	key     [3]string
	body    []byte
}

func (s *CompactStore) Reply(string, json.RawMessage) (any, error) {
	if s.failure != nil {
		return nil, s.failure
	}
	return map[string]any{"ok": true, "compacted": true}, nil
}

func (s *CompactStore) PutSystemEventPayload(_ context.Context, machine, session, id string, body []byte) error {
	s.writes++
	if s.fail {
		return errors.New("private store diagnostic")
	}
	s.key, s.body = [3]string{machine, session, id}, body
	return nil
}

func (s *CompactStore) SystemEventPayloadPage(_ context.Context, machine, session, id string, offset, limit int) ([]byte, error) {
	if s.key != [3]string{machine, session, id} || offset >= len(s.body) {
		return nil, nil
	}
	return s.body[offset:min(offset+limit, len(s.body))], nil
}

type Expand func(context.Context, string, string, json.RawMessage) (string, error)

// CheckLiveCompactSend verifies both the tool receipt and the supervisor's
// short warning. A failed check must never trigger an unchecked second write.
func CheckLiveCompactSend(t *testing.T, send func(*testing.T, *CompactStore, proto.Session, string) (string, error, string, Expand), live, acp proto.Session) {
	acp.Agent, acp.SourceKind, acp.Status, acp.StartedByPersona = "agy", proto.SourceRuntime, proto.StatusIdle, true
	acp.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, IdleCompactIfFull: true}
	const missing = "the compact prompt ended without a new checkpoint"
	text := "  original instruction\n" + strings.Repeat("☀", 1600) + "\n"
	for _, mode := range []string{"legacy", "missing checkpoint", "storage failure", "unknown delivery", "success"} {
		t.Run(mode, func(t *testing.T) {
			store := &CompactStore{fail: mode == "storage failure"}
			target := acp
			store.failure = &rpc.Error{Code: proto.CodeCompactFailed, Message: missing, Data: json.RawMessage(`{"delivered":"none"}`)}
			switch mode {
			case "legacy":
				target = live
				store.failure = &rpc.Error{Code: proto.CodeCompactFailed, Message: "compacting it failed: it did not start compacting within 1m30s"}
			case "unknown delivery":
				store.failure = &rpc.Error{Code: proto.CodeCompactFailed, Message: missing, Data: json.RawMessage(`{"delivered":"unknown"}`)}
			case "success":
				store.failure = nil
			}
			res, err, warning, expand := send(t, store, target, text)
			if mode == "success" {
				if err != nil || !strings.Contains(res, "after compacting") || warning != "" || store.writes != 0 {
					t.Fatalf("successful send: %q %v warning %q writes %d", res, err, warning, store.writes)
				}
				return
			}
			if err == nil || res != "" {
				t.Fatal("a failed compaction passed for a delivery")
			}
			if mode == "legacy" {
				for _, want := range []string{"could not compact live0001 on box", "did not start compacting", "keeps running with its context as it was",
					"nothing was sent", "start a replacement"} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("refusal lacks %q: %v", want, err)
					}
				}
				if store.writes != 0 {
					t.Fatal("no definitive delivery evidence")
				}
				return
			}
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeCompactFailed || !strings.Contains(err.Error(), missing) ||
				strings.Contains(err.Error()+warning, "original instruction") || strings.Contains(err.Error()+warning, "private store diagnostic") {
				t.Fatal("lost error classification or exposed private data")
			}
			if mode == "unknown delivery" {
				if store.writes != 0 || strings.Contains(err.Error(), "expand_event") || !strings.Contains(err.Error(), "may have arrived") {
					t.Fatalf("unsafe retry advice: %v", err)
				}
				return
			}
			if store.writes != 1 || !strings.Contains(warning, "Message not sent") {
				t.Fatalf("draft writes %d, warning %s", store.writes, warning)
			}
			if store.fail {
				if !strings.Contains(warning, "Could not save") || strings.Contains(err.Error(), "expand_event") {
					t.Fatalf("false recovery reference: %v", err)
				}
				return
			}
			id := regexp.MustCompile(`event_[0-9a-f]{32}`).FindString(err.Error())
			if id == "" || !strings.Contains(warning, id) {
				t.Fatalf("missing recovery reference: %v", err)
			}
			page := func(machine, session string, offset int) (string, error) {
				args, _ := json.Marshal(map[string]any{"id": id, "offset": offset})
				return expand(t.Context(), machine, session, args)
			}
			for _, other := range [][2]string{{"box", acp.SessionID}, {"box", "conv1"}, {"server", "other"}} {
				if _, err := page(other[0], other[1], 0); err == nil {
					t.Fatal("another conversation could read the draft")
				}
			}
			var recovered string
			for {
				raw, err := page("server", "conv1", len(recovered))
				var p struct {
					Text string
					Next int `json:"next_offset"`
				}
				if err != nil || json.Unmarshal([]byte(raw), &p) != nil || p.Text == "" {
					t.Fatalf("cannot expand draft: %v", err)
				}
				recovered += p.Text
				if p.Next == 0 {
					break
				}
				if p.Next != len(recovered) || p.Next >= len(text) {
					t.Fatal("invalid page boundary")
				}
			}
			if recovered != text {
				t.Fatal("did not recover the exact original text")
			}
		})
	}
}
