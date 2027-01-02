package httpauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// agents.model_run_slots (#52264): get reads each machine's number from its manager; set takes only a known machine and a
// number in range, and writes only when the change it returned is applied (after the phone card).
func TestModelRunSlotsSetting(t *testing.T) {
	var puts []string
	kept := map[string]int{"slots": 2}
	call := func(_ context.Context, mid, method, path string, body, out any) error {
		if path != "/api/v1/machines/"+mid+"/model-run-slots" || mid == "away" {
			return errors.New("offline")
		}
		if method == "PUT" {
			b, _ := json.Marshal(body)
			puts = append(puts, mid+" "+string(b))
			return json.Unmarshal(b, &kept)
		}
		b, _ := json.Marshal(kept)
		return json.Unmarshal(b, out)
	}
	machines := func() []proto.Machine {
		return []proto.Machine{{ID: "box", Name: "Box"}, {ID: "away", Name: "Away"}}
	}
	canonical := func(id string) string {
		if id == "old-box" { // absorbed by box
			return "box"
		}
		return id
	}
	var get func(context.Context) (string, error)
	var set func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)
	var keys []string
	httpauth.MachineSettings(func() i18n.Lang { return i18n.En }, machines, canonical, call, func(key, title, _, _ string,
		g func(context.Context) (string, error), s func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)) {
		if keys = append(keys, key); key == "agents.model_run_slots" && title != "" {
			get, set = g, s
		}
	})
	if !slices.Equal(keys, []string{"agents.op_guard", "agents.model_run_slots"}) || get == nil {
		t.Fatalf("settings %q", keys)
	}
	listed := func(want string) {
		t.Helper()
		if out, err := get(t.Context()); err != nil || out != want+"\naway (Away): unknown (its manager did not answer)\n" {
			t.Fatalf("get: %q, %v", out, err)
		}
	}
	listed("box (Box): 2 at once")
	for _, bad := range []string{`{"machine":"box"}`, `{"machine":"box","slots":0}`, `{"machine":"box","slots":17}`, `{"machine":"nope","slots":4}`, `{"machine":"away","slots":4}`} {
		if _, apply, err := set(t.Context(), json.RawMessage(bad)); err == nil || apply != nil {
			t.Errorf("set %s was accepted", bad)
		}
	}
	if out, apply, err := set(t.Context(), json.RawMessage(`{"machine":"box","slots":2}`)); err != nil || apply != nil || !strings.Contains(out, "already") {
		t.Fatalf("set to what it is: %q, %v", out, err)
	}
	summary, apply, err := set(t.Context(), json.RawMessage(`{"machine":" old-box ","slots":8}`))
	if err != nil || apply == nil || !strings.Contains(summary, "on Box: from 2 to 8") || len(puts) != 0 {
		t.Fatalf("set: %q, %v, written before approval: %v", summary, err, puts)
	}
	if out, err := apply(t.Context()); err != nil || !strings.Contains(out, "box now answers 8") || len(puts) != 1 || puts[0] != `box {"slots":8}` {
		t.Fatalf("apply: %q, %v, %v", out, err, puts)
	}
	listed("box (Box): 8 at once")
}
