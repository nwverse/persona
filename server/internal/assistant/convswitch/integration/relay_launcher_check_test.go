package integration_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// leasedStore is the handoff tests' store, which also lets a message into the conversations it has.
type leasedStore struct{ *handoffTestStore }

func (s leasedStore) AcquireConversationLease(ctx context.Context, r db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	c, err := s.LogicalConversation(ctx, r.Machine, r.Session)
	return &db.ConversationLease{Machine: r.Machine, Session: r.Session, Epoch: r.Epoch, Kind: r.Kind, ExpiresAt: time.Now().Add(r.TTL)}, c, err
}

func (leasedStore) ConversationSegmentDispatched(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func (leasedStore) MarkConversationSegmentDispatched(context.Context, string, string, string) error {
	return nil
}

// newPinnedRelayRig is newRelayRig in memory: direction lead "chat" runs on gateway gw, which was deleted since, and is pinned
// to claude-work, which its owner uses from its computer's shell: only the computer's list knows it. The default is claude.
func newPinnedRelayRig(t *testing.T) *relayRig {
	t.Helper()
	ctx, st := t.Context(), newHandoffTestStore()
	for key, v := range map[string]any{
		settings.ProfileKey:                map[string]any{"machine_id": "server", "main": "main-chat", "main_machine_id": "server", "leaders": []string{"chat"}},
		"launchers.removed":                []map[string]any{{"name": "gw", "at": time.Now()}},
		models.DiscoveredOptInKey:          map[string]any{"version": 1, "initialized": true, "enabled": []proto.DiscoveredOptInEntry{{Machine: "server", Source: "zshrc", Launcher: "claude-work", Enabled: true}}},
		models.LaunchersManagedKey:         []models.StoredLauncher{},
		models.ModelRecordKey("assistant"): models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.claude"}},
		models.DirectionPinsKey:            map[string]assistantwire.ModelDirectionPin{"chat": {DirectionID: "chat", Provider: "launcher.claude-work"}},
	} {
		must(t, st.PutSetting(ctx, key, v))
	}
	conv := switchedAliasRoot("server")
	conv.Segments[1].Launcher = "gw"
	st.putConv(conv)
	hub := newHandoffTestHub()
	for i := range hub.launchers {
		if hub.launchers[i].Name == "claude-work" {
			hub.launchers[i].Source = "zshrc" // its shell's
		}
	}
	r := &relayRig{hub: &relaySendHub{handoffTestHub: hub}, store: leasedStore{st},
		devs: &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{}}}
	r.status(proto.StatusIdle)
	return r
}

// The computer is away for the first question about a pinned launcher, its list or its engine, and there for the next one. The
// message waits and goes in on the pin, not on the default (#52863).
func TestRelayWaitsForThePinWhenTheComputerComesBackBetweenTwoQuestions(t *testing.T) {
	for name, method := range map[string]string{
		"its list":   assistant.DeviceLaunchersList,
		"its engine": "assistant.segment.check",
	} {
		t.Run(name, func(t *testing.T) {
			r := newPinnedRelayRig(t)
			var mu sync.Mutex
			away, dropped := true, 0
			r.hub.drops = func(p assistant.DeviceCall) error {
				mu.Lock()
				defer mu.Unlock()
				var about struct{ Launcher string }
				_ = json.Unmarshal(p.Params, &about)
				if !away || p.Method != method || method == "assistant.segment.check" && about.Launcher != "claude-work" {
					return nil
				}
				dropped++
				return apierr.ErrOffline
			}
			r.start()
			if res := r.relay(t, "words"); res.IsError {
				t.Fatalf("conversation_send: %+v, want it queued", res)
			}
			mu.Lock()
			failed := dropped
			away = false
			mu.Unlock()
			if sent, _ := r.hub.sentTo("active"); failed == 0 || len(sent) != 0 {
				t.Fatalf("%d questions failed, and chat was sent %+v, want it to wait", failed, sent)
			}
			r.hub.back.Store(time.Now().UnixNano())
			r.settle(t, "the message goes in", func() bool {
				r.later(t, time.Minute)
				sent, _ := r.hub.sentTo("active")
				return len(sent) != 0
			})
			if sent, told := r.hub.sentTo("active"); len(sent) != 1 || sent[0].Launcher != "claude-work" || told != 0 {
				t.Fatalf("chat was sent %+v, the owner told %d times, want it once on the pin", sent, told)
			}
		})
	}
}

// A computer that answers that it has no such launcher, or that it is another agent's, has answered: the message goes to the
// default at once.
func TestRelayLeavesAPinThatTheComputerRefuses(t *testing.T) {
	for name, change := range map[string]func(*handoffTestHub){
		"not listed":    func(h *handoffTestHub) { h.launchers = h.launchers[:1] },
		"no engine":     func(h *handoffTestHub) { delete(h.engines, "claude-work") },
		"another agent": func(h *handoffTestHub) { h.engines["claude-work"] = "codex" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newPinnedRelayRig(t)
			change(r.hub.handoffTestHub)
			r.start()
			res := r.relay(t, "words")
			if sent, _ := r.hub.sentTo("active"); res.IsError || len(sent) != 1 || sent[0].Launcher != "claude" {
				t.Fatalf("conversation_send: %+v, chat was sent %+v, want it on the default", res, sent)
			}
		})
	}
}
