package entrysources

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func (h *fakeHost) DirectionKey(_ context.Context, id string) (string, error) {
	if h.directionKey != nil {
		return h.directionKey(id)
	}
	return id, nil
}

func TestDecisionDirectionTagUsesStableKey(t *testing.T) {
	// Class 1: before handoff the tag spells the conversation id, and the parser reads it back.
	h := &fakeHost{}
	c := New(h)
	if got := c.directionTagOf(context.Background(), "x"); got != "direction:x" {
		t.Fatalf("tag = %q", got)
	}
	if got := DecisionDirection(proto.AssistantEntry{Tag: []string{"direction:x"}}); got != "x" {
		t.Fatalf("parsed direction = %q", got)
	}

	// Class 2: the root maps the new lead y to the fixed x; the stored tag stays x for continuity.
	h.directionKey = func(id string) (string, error) {
		if id == "y" {
			return "x", nil
		}
		return id, nil
	}
	if got := c.directionTagOf(context.Background(), "y"); got != "direction:x" {
		t.Fatalf("takeover tag = %q", got)
	}

	// Class 3: x leading a new direction maps to a distinct key and does not reuse y's tag.
	h.directionKey = func(id string) (string, error) {
		if id == "x" {
			return "dir_seat_3", nil
		}
		return id, nil
	}
	if got := c.directionTagOf(context.Background(), "x"); got != "direction:dir_seat_3" {
		t.Fatalf("new-direction tag = %q", got)
	}

	// An identity read failure drops the direction tag rather than storing a raw conversation id.
	h.directionKey = func(string) (string, error) { return "", errors.New("succession") }
	if got := c.directionTagOf(context.Background(), "x"); got != "" {
		t.Fatalf("mapping error must not emit a direction tag, got %q", got)
	}
}
