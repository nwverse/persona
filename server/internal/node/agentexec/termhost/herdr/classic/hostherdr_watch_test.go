package classic

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

func TestSubscriptionsCoverEachPane(t *testing.T) {
	subs := Subscriptions([]string{"w1:p1", "w2:p3"})
	var status []string
	for _, s := range subs {
		if s["type"] == "pane.agent_status_changed" {
			status = append(status, s["pane_id"])
		} else if s["pane_id"] != "" {
			t.Fatalf("lifecycle subscription with a pane: %v", s)
		}
	}
	if len(status) != 2 || status[0] != "w1:p1" || status[1] != "w2:p3" {
		t.Fatalf("status subscriptions %v", status)
	}
}

// TestHerdrStatusEventsAreUrgent is urgent into or out of blocked, in the names herdr 0.9 sends (dotted, like the
// subscriptions: #751 found the node only knew the underscored ones) and older herdrs send.
func TestHerdrStatusEventsAreUrgent(t *testing.T) {
	dir, err := os.MkdirTemp("", "herdr")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := herdr.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	status := func(event, pane, s string) string {
		return `{"event":"` + event + `","data":{"agent":"claude","agent_status":"` + s + `","pane_id":"` + pane + `","workspace_id":"w1"}}` + "\n"
	}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = bufio.NewReader(conn).ReadBytes('\n')
		_, _ = conn.Write([]byte(`{"id":"persona:events","result":{"type":"subscription_started"}}` + "\n" +
			status("pane.agent_status_changed", "w1:p1", "working") +
			status("pane.agent_status_changed", "w1:p1", "blocked") +
			status("pane.agent_status_changed", "w1:p1", "working") +
			status("pane.agent_status_changed", "w1:p1", "idle") +
			status("pane.agent_status_changed", "w1:p2", "blocked") +
			`{"event":"pane.updated","data":{"pane_id":"w1:p1"}}` + "\n"))
	}()
	h := NewHost(&herdr.Client{Socket: sock}, nil)
	var got []bool
	_ = h.Watch(context.Background(), []host.PaneRef{{ID: "w1:p1"}, {ID: "w1:p2"}}, func(urgent bool) { got = append(got, urgent) })
	want := []bool{false, true, true, true, false, true, false} // started, first status, into, out of, idle, older name, lifecycle
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("urgent %v, want %v", got, want)
	}
}
