package update

import (
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
)

// A node without an update manager answers for its bundle and refuses every update transaction.
func TestServiceWithoutAManager(t *testing.T) {
	bundled := NewService(nil, nil, nodeupdate.NewAppBundle("darwin", "/Applications/Persona Link.app/Contents/Helpers/persona-node"),
		log.New(io.Discard, "", 0).Printf)
	if bundled.ManagedBy() == "" {
		t.Error("the bundle's updater is not reported")
	}
	if _, err := bundled.Handle(t.Context(), nodeproto.MethodUpdateTriggerBundle, json.RawMessage(`{"channel":"evil://payload"}`)); err == nil ||
		!strings.Contains(err.Error(), "invalid bundle update channel") {
		t.Errorf("trigger_bundle did not reach the bundle: %v", err)
	}
	for name, s := range map[string]*Service{"stdio": bundled, "built without one": nil} {
		if ok, reason := s.Capability(); ok || reason == "" {
			t.Errorf("%s: capability %v %q", name, ok, reason)
		}
		s.SetGraceSetter(nil)
		if s.LineWritten() != nil {
			t.Errorf("%s: watches replies for an update it cannot take", name)
		}
		for _, method := range []string{"node.update.begin", "node.update.chunk", "node.update.commit", "node.update.abort", "node.update.confirm"} {
			if _, err := s.Handle(t.Context(), method, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "unavailable") {
				t.Errorf("%s: %s: %v", name, method, err)
			}
		}
		done, err := s.Enter()
		if err != nil {
			t.Errorf("%s: ordinary work refused: %v", name, err)
			continue
		}
		done()
	}
}
