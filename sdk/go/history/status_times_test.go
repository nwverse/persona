package history

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRepairStatusTimes(t *testing.T) {
	raw := []byte(`{"state":"running","calls":12,"slow_pending":true,"since":"2026-01-01T00:00:00Z","until":"","slow_until":"private invalid time","pace":{"watch_until":42,"not_before":"bad","mult":2,"quiet":[["bad","2026-01-01T00:00:00Z"]]},"local_pace":{"paused_since":false},"last_slow":{"at":""},"chats":{"example":{"updated_at":"bad","read":7}},"unknown":{"at":"keep me"}}`)
	fixed, count, err := RepairStatusTimes(raw)
	if err != nil || count != 8 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	if strings.Contains(string(fixed), "private invalid time") || !strings.Contains(string(fixed), "keep me") {
		t.Fatal("repair changed unknown data or kept a bad timestamp")
	}
	var got struct {
		State       string
		Calls       int
		SlowPending bool `json:"slow_pending"`
	}
	if err := json.Unmarshal(fixed, &got); err != nil || got.State != "running" || got.Calls != 12 || !got.SlowPending {
		t.Fatalf("state=%+v err=%v", got, err)
	}
	again, count, err := RepairStatusTimes(fixed)
	if err != nil || count != 0 || string(again) != string(fixed) {
		t.Fatal("repair was not idempotent")
	}
}

func TestRepairStatusTimesKeepsValidBytesAndRejectsBrokenJSON(t *testing.T) {
	for _, raw := range []string{`null`, `{ "slow_until":null, "pace":{"watch_until":"2026-01-01T00:00:00Z"}}`} {
		got, count, err := RepairStatusTimes([]byte(raw))
		if err != nil || count != 0 || string(got) != raw {
			t.Fatalf("count=%d err=%v", count, err)
		}
	}
	for _, raw := range []string{`{"slow_until":`, `{"pace":"invalid structure"}`} {
		if _, _, err := RepairStatusTimes([]byte(raw)); err == nil {
			t.Fatal("accepted malformed structure")
		}
	}
}
