package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestConversationProjectionReleasesBetweenBatches(t *testing.T) {
	d, url := historyDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	p := ConversationPage{MachineID: "box", SessionID: "history", History: "first", ThroughSeq: 1030, Tail: true}
	for i := 1; i <= p.ThroughSeq; i++ {
		p.Items = append(p.Items, historyItem(fmt.Sprint(i), i, "Message"))
	}
	p.Items[255] = proto.Item{ID: "call", Seq: 256, Kind: proto.KindToolUse, ToolName: "ask_user", ToolUseID: "question"}
	p.Items[256] = proto.Item{ID: "answer", Seq: 257, Kind: proto.KindToolResult, ToolUseID: "question", Text: "Yes"}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	reader, err := Open(ctx, url, ManagerSet, WithMaxConns(1), WithRolePool(PoolBackground, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	read := func(ctx context.Context) (proto.UserInputIndex, error) {
		return reader.ConversationHighlights(ctx, p.MachineID, p.SessionID, p.History, p.ThroughSeq, nil, nil)
	}
	fg, bg := reader.pool.primary, reader.pool.pick(Background(ctx))
	var checkpoint string
	page := func() error {
		_, err := reader.readConversationPage(ctx, "box", "history", "first", &checkpoint, conversationItemsQuery(false), "box", "history", "first", 0, 1, 1)
		return err
	}
	if err := page(); err != nil {
		t.Fatal(err)
	}
	correction := p
	correction.ExpectedHistory = p.History
	correction.ThroughSeq, correction.Tail = 1, false
	correction.Items = []proto.Item{historyItem("1", 1, "Correction")}
	if err := d.PutConversationPage(ctx, correction); err != nil {
		t.Fatal(err)
	}
	if err := page(); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("accepted mixed checkpoints: %v", err)
	}
	before := fg.p.Stat().AcquireCount()
	projected, err := read(ctx)
	if err != nil || projected.Total == 0 || fg.p.Stat().AcquireCount()-before < 2 {
		t.Fatalf("projection did not page: %v", err)
	}
	for _, newest := range []bool{false, true} {
		before = fg.p.Stat().AcquireCount()
		rows, err := reader.ConversationItems(ctx, "box", "history", "first", 0, p.ThroughSeq, 520, newest)
		if err != nil || len(rows) != 520 || fg.p.Stat().AcquireCount()-before < 3 {
			t.Fatalf("paged items: %d %v", len(rows), err)
		}
		first := 1
		if newest {
			first = p.ThroughSeq - len(rows) + 1
		}
		for i, row := range rows {
			if row.Item.Seq != first+i {
				t.Fatalf("order at %d: %d", i, row.Item.Seq)
			}
		}
	}
	if _, err := d.pool.Exec(ctx, `UPDATE conversation_histories SET nav_history=''`); err != nil {
		t.Fatal(err)
	}
	before = bg.p.Stat().AcquireCount()
	fallback, err := read(ctx)
	if err != nil || bg.p.Stat().AcquireCount()-before < 4 || fallback.Total != projected.Total {
		t.Fatalf("fallback: %d projected: %d err=%v", fallback.Total, projected.Total, err)
	}
	for i, pos := range projected.Inputs {
		if !pos.Equal(fallback.Inputs[i]) {
			t.Fatalf("mismatch at %d: %+v %+v", i, pos, fallback.Inputs[i])
		}
	}
	for _, role := range []PoolRole{PoolPrimary, PoolBackground} {
		held, err := reader.pool.Acquire(WithRole(ctx, role))
		if err != nil {
			t.Fatal(err)
		}
		wait, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			if role == PoolPrimary {
				_, err := reader.ConversationItems(wait, "box", "history", "first", 0, 1030, 10, true)
				done <- err
			} else {
				_, err := read(wait)
				done <- err
			}
		}()
		pool := reader.pool.pick(WithRole(ctx, role))
		for pool.waiting.Load() == 0 && ctx.Err() == nil {
			<-time.After(time.Millisecond)
		}
		stop()
		err = <-done
		held.Release()
		if !errors.Is(err, context.Canceled) || pool.waiting.Load() != 0 || pool.p.Stat().AcquiredConns() != 0 {
			t.Fatalf("wait cancellation: %v", err)
		}
	}
}
