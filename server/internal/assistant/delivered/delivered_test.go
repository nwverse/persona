package delivered

import (
	"testing"
	"time"
)

func TestOf(t *testing.T) {
	tests := []struct {
		name string
		f    Facts
		want Level
	}{
		{name: "empty open", f: Facts{}, want: None},
		{name: "supervisor accepted user check", f: Facts{UserCheck: true}, want: Delivered},
		{name: "closed wins over stale user check", f: Facts{Done: true, UserCheck: true}, want: Satisfied},
		{name: "done only", f: Facts{Done: true}, want: Satisfied},
		{name: "cancelled excluded", f: Facts{UserCheck: true, Cancelled: true}, want: None},
		{name: "start error excluded", f: Facts{UserCheck: true, StartError: "boom"}, want: None},
		{name: "cancelled done", f: Facts{Done: true, Cancelled: true}, want: None},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Of(tc.f); got != tc.want {
				t.Fatalf("Of() = %v, want %v", got, tc.want)
			}
			if want := tc.want == Delivered; PendingOwnerCheck(tc.f) != want {
				t.Fatalf("PendingOwnerCheck() = %v, want %v for %+v", PendingOwnerCheck(tc.f), want, tc.f)
			}
		})
	}
}

func TestRoundStampTruncatesMicrosecondsAndZero(t *testing.T) {
	if got := RoundStamp(time.Time{}); got != "" {
		t.Fatalf("zero stamp = %q, want empty", got)
	}
	at := time.Date(2026, 12, 12, 3, 4, 5, 123456789, time.UTC)
	if got := RoundStamp(at); got != "2026-12-12T03:04:05.123456Z" {
		t.Fatalf("RoundStamp() = %q", got)
	}
}

func TestAdvisory(t *testing.T) {
	checkAt := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)
	open := Edge{ID: "open", Title: "Open work", Facts: Facts{}}
	done := Edge{ID: "done", Title: "Closed", Facts: Facts{Done: true}}
	uc := Edge{ID: "uc", Title: "Owner check", Facts: Facts{UserCheck: true}, CheckAt: checkAt}

	t.Run("all terminal stays silent", func(t *testing.T) {
		if _, _, ok := Advisory([]Edge{done}, time.Time{}); ok {
			t.Fatal("all satisfied must not raise a delivered advisory")
		}
	})
	t.Run("one user check plus done emits stable key", func(t *testing.T) {
		prereqs, key, ok := Advisory([]Edge{uc, done}, time.Time{})
		if !ok || len(prereqs) != 1 || prereqs[0].ID != "uc" {
			t.Fatalf("Advisory() = %+v %q %v", prereqs, key, ok)
		}
		want := KeyPrefix + "done,uc@uc:uc@2026-12-12T02:00:00Z"
		if key != want {
			t.Fatalf("key = %q, want %q", key, want)
		}
		// Order independence.
		if _, key2, _ := Advisory([]Edge{done, uc}, time.Time{}); key2 != key {
			t.Fatalf("key not order-independent: %q vs %q", key2, key)
		}
	})
	t.Run("open edge blocks", func(t *testing.T) {
		if _, _, ok := Advisory([]Edge{uc, open}, time.Time{}); ok {
			t.Fatal("an unresolved open prerequisite must block the advisory")
		}
	})
	t.Run("cancelled and failed edges block", func(t *testing.T) {
		cancelled := Edge{ID: "c", Facts: Facts{UserCheck: true, Cancelled: true}}
		failed := Edge{ID: "f", Facts: Facts{UserCheck: true, StartError: "boom"}}
		if _, _, ok := Advisory([]Edge{uc, cancelled}, time.Time{}); ok {
			t.Fatal("cancelled edge must block")
		}
		if _, _, ok := Advisory([]Edge{uc, failed}, time.Time{}); ok {
			t.Fatal("failed edge must block")
		}
	})
	t.Run("reopen rotates key", func(t *testing.T) {
		reopened := time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)
		_, key, ok := Advisory([]Edge{uc}, reopened)
		if !ok || key == KeyPrefix+"uc@uc:uc@2026-12-12T02:00:00Z" {
			t.Fatalf("reopen did not rotate key: %q ok=%v", key, ok)
		}
	})
}
