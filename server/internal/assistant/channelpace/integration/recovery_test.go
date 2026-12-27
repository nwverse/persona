//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

type recoveryStore struct {
	platformtest.ChannelStore
	settled chan db.ChannelAdmission
}

func (s *recoveryStore) UpdateChannelAdmission(ctx context.Context, row db.ChannelAdmission, settings map[string]any, expected map[string]int64) (bool, error) {
	ok, err := s.ChannelStore.UpdateChannelAdmission(ctx, row, settings, expected)
	if ok && row.State != assistantwire.ChannelAccepted {
		s.settled <- row
	}
	return ok, err
}

func TestAcceptedChannelMessageSurvivesRestartRefusal(t *testing.T) {
	store := &recoveryStore{settled: make(chan db.ChannelAdmission, 1)}
	run := channel.Run{ID: "examplechat_one", Channel: "examplechat", ReplyTo: "one", MachineID: machine, SessionID: session, MsgIDs: []string{"examplechat-one"}, Started: time.Now()}
	checkpoint, err := json.Marshal(map[string]any{"turn": map[string]any{"run": run, "send": map[string]string{"session_id": session, "client_msg_id": run.MsgIDs[0], "text": "Continue"}}})
	if err != nil {
		t.Fatal(err)
	}
	seq, err := store.InsertChannelAdmission(t.Context(), db.ChannelAdmission{ChannelAdmissionRef: db.ChannelAdmissionRef{Channel: run.Channel}, MessageID: run.ReplyTo, Checkpoint: checkpoint, Payload: []byte(`{"Message":{"id":"one","text":"Continue"}}`)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &conversationHub{sent: map[string][]string{}, sending: func(n int) error {
		if n == 1 {
			return &rpc.Error{Code: "node_restarting"}
		}
		return nil
	}}
	waiting := make(chan struct{}, 1)
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(format string, args ...any) {
		if strings.HasPrefix(format, "channels: deliver admission") {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}})
	t.Cleanup(s.Close)
	// A provider redelivery loads the existing queue before deduplication.
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: run.Channel, Message: json.RawMessage(`{"id":"one","text":"Continue"}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
	case row := <-store.settled:
		t.Fatalf("premature settlement: %s", row.State)
	case <-time.After(5 * time.Second):
		t.Fatal("no refusal")
	}
	row, err := store.ChannelAdmission(t.Context(), seq)
	if err != nil || row.State != assistantwire.ChannelAccepted || len(row.Payload) == 0 || len(row.Checkpoint) == 0 || row.Notice != "" {
		t.Fatalf("lost pending receipt: state=%s err=%v", row.State, err)
	}
	s.NodeConnected(t.Context(), machine)
	select {
	case row = <-store.settled:
		asks, sent := h.seen()
		if row.State != assistantwire.ChannelDelivered || len(asks) != 1 || asks[0]["client_msg_id"] != run.MsgIDs[0] || len(sent) != 0 {
			t.Fatalf("state=%s sends=%d notices=%d", row.State, len(asks), len(sent))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("recovery missed the pending message")
	}
}
