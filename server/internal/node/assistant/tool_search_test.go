package assistant

import (
	"sync"
	"testing"
)

func TestToolSearchForPolicyMatrix(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		known    bool
		own      bool
		refused  bool
		wantEnv  string
		wantOff  bool
	}{
		{"refused beats own and anthropic", "", true, true, true, "false", true},
		{"refused beats unknown", "https://gw.example", false, false, true, "false", true},
		{"own leaves unset", "", true, true, false, "", false},
		{"unknown leaves unset", "https://gw.example", false, false, false, "", false},
		{"anthropic default empty enables", "", true, false, false, "true", false},
		{"anthropic official URL enables", "https://api.anthropic.com", true, false, false, "true", false},
		{"third-party gateway disables", "https://gw.example", true, false, false, "false", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ToolSearchFor(tc.endpoint, tc.known, tc.own, tc.refused)
			if got.Env() != tc.wantEnv || got.ForceOff() != tc.wantOff {
				t.Fatalf("ToolSearchFor(%q, known=%v, own=%v, refused=%v) = (%q, %v), want (%q, %v)",
					tc.endpoint, tc.known, tc.own, tc.refused, got.Env(), got.ForceOff(), tc.wantEnv, tc.wantOff)
			}
		})
	}
}

func TestToolSearchRefusalBookIsolationAndConcurrency(t *testing.T) {
	book := NewToolSearchRefusalBook()
	const gw1 = "https://gw1.example"
	const gw2 = "https://gw2.example"

	if !book.Note("/dir1", "gw", "m1", gw1) {
		t.Fatal("first refusal must report news")
	}
	if book.Note("/dir1", "gw", "m1", gw1) {
		t.Fatal("duplicate refusal for same endpoint must not report news")
	}
	if !book.Refused("/dir1", "gw", "m1", gw1) {
		t.Fatal("recorded refusal must match")
	}
	if book.Refused("/dir2", "gw", "m1", gw1) {
		t.Fatal("refusal leaked across node directories")
	}
	if book.Refused("/dir1", "gw", "m2", gw1) {
		t.Fatal("refusal leaked across models")
	}
	if book.Refused("/dir1", "gw", "m1", gw2) {
		t.Fatal("refusal matched different endpoint")
	}
	if !book.Note("/dir1", "gw", "m1", gw2) {
		t.Fatal("refusal on changed endpoint must report news")
	}
	if book.Refused("/dir1", "gw", "m1", gw1) || !book.Refused("/dir1", "gw", "m1", gw2) {
		t.Fatal("endpoint update did not replace prior refusal")
	}

	// Concurrent reads/writes under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				book.Note("/dir1", "gw", "m-race", gw1)
				_ = book.Refused("/dir1", "gw", "m-race", gw1)
			}
		}()
	}
	wg.Wait()

	if !ToolSearchStale("claude", false, true) {
		t.Fatal("claude process without forceOff on refused endpoint must be stale")
	}
	if ToolSearchStale("claude", true, true) || ToolSearchStale("codex", false, true) || ToolSearchStale("claude", false, false) {
		t.Fatal("ToolSearchStale reported false positive")
	}
}
