package proto

import (
	"encoding/json"
	"testing"
	"time"
)

func TestContextSampleWireAndCopy(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var row Session
	row.SetContextSampleTime(at)
	copy := row
	copy.SetContextSampleTime(at.Add(time.Minute))
	if !row.ContextSampleTime().Equal(at) {
		t.Fatal("copy mutated original sample")
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var got Session
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !got.ContextSampleTime().Equal(at) {
		t.Fatalf("wire lost sample: %s", raw)
	}
	copy.SetContextSampleTime(time.Time{})
	if !copy.ContextSampleTime().IsZero() {
		t.Fatal("sample not cleared")
	}
}
