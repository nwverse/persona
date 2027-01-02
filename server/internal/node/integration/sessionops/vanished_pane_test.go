package sessionops_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/rpc"
)

type vanishedPane struct {
	termflow.View
	termflow.Dialogs
	termflow.Readiness
	log *log.Logger
}

func (v *vanishedPane) Logf(format string, args ...any) { v.log.Printf(format, args...) }

func (v *vanishedPane) RefreshPaneAfterExit(string, bool) {}

func (v *vanishedPane) PaneReady(context.Context, string, inputwire.SendOptions) error {
	return classic.HerdrPaneError(&herdr.Error{Code: "pane_not_found"})
}

func paneCheckRefusal(t *testing.T, err error) (string, map[string]any) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("not a refusal: %v", err)
	}
	data := map[string]any{}
	_ = json.Unmarshal(re.Data, &data)
	return re.Code, data
}

// A screen_unreadable says why the read failed: its class in read_error, its error in the node's log (#36072).
func TestCheckPaneRefusesVanishedPane(t *testing.T) {
	var logs bytes.Buffer
	v := &vanishedPane{log: log.New(&logs, "", 0)}
	n := termflow.NewInput(termflow.NewPaneIO(nil, v), v, nil, switchflow.Flow{}, nil, nil, 0)
	for _, tc := range []struct {
		ReadBox bool
		reason  string
		class   any
	}{
		{reason: "terminal_finished"},
		{ReadBox: true, reason: "screen_unreadable", class: "terminal_finished"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			err := n.Check(t.Context(), "w1:p1", v, inputwire.SendOptions{ReadBox: tc.ReadBox})
			if code, data := paneCheckRefusal(t, err); code != termflow.NotDelivered || data["reason"] != tc.reason || data["read_error"] != tc.class || data["delivered"] != sessionexec.DeliveredNone {
				t.Fatalf("pane check = %v, data = %v, want %s", err, data, tc.reason)
			}
		})
	}
	if got := logs.String(); !strings.Contains(got, "w1:p1 refused: screen unreadable (herdr host, terminal_finished): ") || !strings.Contains(got, "pane_not_found") {
		t.Fatalf("node log %q lacks the read's error", got)
	}
}
