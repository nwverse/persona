package devices

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestConfigureNodeForwardsHubFeatures(t *testing.T) {
	_, _, m, _ := dirsHub(t)
	f := connectDirsNode(t, m)
	features := []string{nodeproto.PersonaContracts, "future_feature"}
	raw, _ := json.Marshal(features)
	for _, tt := range []struct {
		name  string
		reply *devicewire.ConnectedReply
		want  []string
	}{
		{"current hub", &devicewire.ConnectedReply{Configure: map[string]json.RawMessage{"hub_features": raw}}, features},
		{"old hub reconnect", &devicewire.ConnectedReply{}, []string{}},
		{"hub unavailable", nil, []string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m.configureNode(context.Background(), m.peer, tt.reply, true)
			f.mu.Lock()
			last := f.configure[len(f.configure)-1]
			f.mu.Unlock()
			var got []string
			if err := json.Unmarshal(last["hub_features"], &got); err != nil {
				t.Fatalf("hub_features missing or invalid: %s (%v)", last["hub_features"], err)
			}
			if got == nil || !slices.Equal(got, tt.want) {
				t.Fatalf("hub_features = %v, want %v", got, tt.want)
			}
		})
	}
}

type heldHubHandoff struct {
	Host
	ready, release chan struct{}
}

func (h heldHubHandoff) Call(ctx context.Context, method string, params, out any) error {
	err := h.Host.Call(ctx, method, params, out)
	if method == devicewire.MethodConnected {
		close(h.ready)
		<-h.release
	}
	return err
}

func TestLiveHubFeaturesFollowAConcurrentHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, m, _ := dirsHub(t)
		node := connectDirsNode(t, m)
		hub := d.host()
		hub.reply.Configure = map[string]json.RawMessage{"hub_features": json.RawMessage(`["old"]`)}
		gate := heldHubHandoff{Host: hub, ready: make(chan struct{}), release: make(chan struct{})}
		d.opts.Hub = gate
		done := make(chan bool, 1)
		go func() { done <- m.configureConnectedNode(t.Context(), m.peer, time.Now(), true) }()
		<-gate.ready
		live := make(chan error, 1)
		go func() {
			_, err := d.Call(t.Context(), devicewire.NodeCall{MachineID: m.cfg.ID, Method: nodeproto.MethodConfigure,
				Params: json.RawMessage(`{"hub_features":["new"]}`)})
			live <- err
		}()
		synctest.Wait()
		close(gate.release)
		if !<-done {
			t.Fatal("node configure during the handshake failed")
		}
		if err := <-live; err != nil {
			t.Fatal(err)
		}
		node.mu.Lock()
		defer node.mu.Unlock()
		var got []string
		for _, call := range node.configure {
			got = append(got, string(call["hub_features"]))
		}
		want := []string{`["old"]`, `["new"]`}
		if !slices.Equal(got, want) {
			t.Fatalf("node received hub_features in order %v, want %v", got, want)
		}
	})
}
