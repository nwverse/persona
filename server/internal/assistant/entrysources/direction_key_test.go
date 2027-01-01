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
	ctx := context.Background()
	// Class 1: before handoff the tag spells the conversation id, and the parser reads it back.
	h := &fakeHost{}
	c := New(h)
	if got, err := c.directionTagOf(ctx, "x"); err != nil || got != "direction:x" {
		t.Fatalf("tag = %q, %v", got, err)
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
	if got, err := c.directionTagOf(ctx, "y"); err != nil || got != "direction:x" {
		t.Fatalf("takeover tag = %q, %v", got, err)
	}

	// Class 3: x leading a new direction maps to a distinct key and does not reuse y's tag.
	h.directionKey = func(id string) (string, error) {
		if id == "x" {
			return "dir_seat_3", nil
		}
		return id, nil
	}
	if got, err := c.directionTagOf(ctx, "x"); err != nil || got != "direction:dir_seat_3" {
		t.Fatalf("new-direction tag = %q, %v", got, err)
	}

	// A mapping failure is returned so the decision is not written with a raw conversation id.
	h.directionKey = func(string) (string, error) { return "", errors.New("succession") }
	if got, err := c.directionTagOf(ctx, "x"); err == nil || got != "" {
		t.Fatalf("expected error and empty tag, got %q, %v", got, err)
	}
}
