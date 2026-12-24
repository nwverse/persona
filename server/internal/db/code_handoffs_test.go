package db

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCodeHandoffs(t *testing.T) {
	ctx := t.Context()
	d, err := Open(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	h := CodeHandoff{ID: "ho_1", Phase: "preparing", TodoID: "todo_1", SourceMachine: "a", TargetMachine: "b",
		ExpiresAt: time.Now().Add(time.Hour), Detail: json.RawMessage(`{"commit": "1"}`)}
	if err := d.AddCodeHandoff(ctx, h); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.CodeHandoff(ctx, "ho_1")
	if err != nil || !ok || got.Revision != 1 || got.Phase != "preparing" || got.CreatedAt.IsZero() {
		t.Fatalf("read back %+v, %v, %v", got, ok, err)
	}
	got.Phase = "sent"
	if ok, err := d.UpdateCodeHandoff(ctx, got); err != nil || !ok {
		t.Fatalf("update: %v, %v", ok, err)
	}
	if ok, err := d.UpdateCodeHandoff(ctx, got); err != nil || ok {
		t.Errorf("a write from an old revision went through: %v, %v", ok, err)
	}
	got.Phase, got.Revision = "gone", 2
	if _, err := d.UpdateCodeHandoff(ctx, got); err == nil {
		t.Error("a phase the table does not know was stored")
	}
	for _, id := range []string{"ho_2", "ho_3"} {
		h.ID, h.Phase = id, "deleted"
		if err := d.AddCodeHandoff(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	all, err := d.CodeHandoffs(ctx, 1)
	if err != nil || len(all) != 2 {
		t.Errorf("the open one and one closed: %d rows, %v", len(all), err)
	}
	if _, ok, err := d.CodeHandoff(ctx, "ho_9"); ok || err != nil {
		t.Errorf("a missing row: %v, %v", ok, err)
	}
}
