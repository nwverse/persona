package turnread

import (
	"context"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// After pages a transcript by after_seq until it is read or most items are, and leaves out what a computer that
// ignores after_seq answers at or before it; Turns splits what was read into turns, injected prompts included.
func TestAfterPagesBySeqAndTurnsSplitsThem(t *testing.T) {
	var flat []proto.Item
	for i := 1; i <= 7; i++ {
		flat = append(flat,
			proto.Item{Seq: 2*i - 1, Role: "user", Kind: proto.KindText, Text: "ask " + strconv.Itoa(i)},
			proto.Item{Seq: 2 * i, Role: "assistant", Kind: proto.KindText, Text: "reply " + strconv.Itoa(i)})
	}
	pages, ignoring := 0, false
	base := platformtest.NewBase(t)
	base.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method != assistantwire.DeviceSessionItems {
			return nil, assistantwire.ErrNoDevice
		}
		pages++
		p := params.(map[string]any)
		if ignoring {
			return map[string]any{"items": flat}, nil
		}
		after := p["after_seq"].(int)
		var page []proto.Item
		for _, it := range flat {
			if it.Seq > after && len(page) < 3 {
				page = append(page, it)
			}
		}
		more := len(page) > 0 && page[len(page)-1].Seq < flat[len(flat)-1].Seq
		return map[string]any{"items": page, "more_after": more}, nil
	})
	ctx := t.Context()
	items, more, err := After(ctx, base, "node", "conv", 4, 100)
	if err != nil || more || len(items) != 10 || items[0].Seq != 5 || pages != 4 {
		t.Fatalf("after 4: %d items from %d, more %v, %d pages, %v", len(items), items[0].Seq, more, pages, err)
	}
	turns := Turns(items)
	if len(turns) != 5 || turns[0][0].Text != "ask 3" || turns[4][1].Text != "reply 7" {
		t.Fatalf("turns: %v", turns)
	}
	if items, more, _ := After(ctx, base, "node", "conv", 4, 5); !more || len(items) != 6 {
		t.Fatalf("at most 5: %d items, more %v", len(items), more)
	}
	ignoring = true
	if items, more, _ := After(ctx, base, "node", "conv", 10, 100); more || len(items) != 4 || items[0].Seq != 11 {
		t.Fatalf("a computer that answers everything: %d items, more %v", len(items), more)
	}
	if seq, _ := LastSeq(ctx, base, "node", "conv"); seq != 14 {
		t.Fatalf("LastSeq = %d", seq)
	}
	// A turn Persona woke (an injected prompt with no owner id) is a turn of its own.
	notice := proto.Item{Seq: 20, Role: "user", Kind: proto.KindText, Text: "task done"}
	split := Turns([]proto.Item{flat[0], flat[1], notice, {Seq: 21, Role: "assistant", Kind: proto.KindText, Text: "noted"}})
	if len(split) != 2 || len(split[1]) != 2 || split[1][0].Seq != 20 || split[1][1].Seq != 21 {
		t.Fatalf("injected turn: %v", split)
	}
}
