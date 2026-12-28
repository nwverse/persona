package runtimereg

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSelectCodexThreadOrdering(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

	// Live beats offline even when offline has a newer UpdatedAt.
	if !SelectCodexThread("paseo-b", true, at, "paseo-a", false, at.Add(time.Hour)) {
		t.Fatal("live session must beat newer offline session")
	}
	if SelectCodexThread("paseo-a", false, at.Add(time.Hour), "paseo-b", true, at) {
		t.Fatal("offline session must not beat live session")
	}

	// Same liveness: newer UpdatedAt wins.
	if !SelectCodexThread("paseo-z", true, at.Add(time.Second), "paseo-a", true, at) {
		t.Fatal("newer session must win on equal liveness")
	}
	if SelectCodexThread("paseo-a", true, at, "paseo-z", true, at.Add(time.Second)) {
		t.Fatal("older session must not beat newer session")
	}

	// Same liveness and timestamp: lexicographically lower session ID breaks ties.
	if !SelectCodexThread("paseo-b", true, at, "paseo-c", true, at) {
		t.Fatal("lower session ID must win tie")
	}
	if SelectCodexThread("paseo-c", true, at, "paseo-b", true, at) {
		t.Fatal("higher session ID must not win tie")
	}
	if SelectCodexThread("paseo-b", true, at, "paseo-b", true, at) {
		t.Fatal("identical candidate must not replace current")
	}
}

func TestParseCodexThreads(t *testing.T) {
	valid := func(sid, thread string) bool { return sid != "bad" && thread == "t-1" }
	got := ParseCodexThreads(json.RawMessage(`{"sessions":[
		{"session_id":"paseo-1","codex_thread":"t-1"},
		{"session_id":"bad","codex_thread":"t-1"},
		{"session_id":"paseo-2","codex_thread":"bad"}
	]}`), valid)
	if len(got) != 1 || got["paseo-1"] != "t-1" {
		t.Fatalf("ParseCodexThreads = %v", got)
	}
	if got := ParseCodexThreads(json.RawMessage(`not json`), valid); got != nil {
		t.Fatalf("invalid json returned %v", got)
	}
	if got := ParseCodexThreads(json.RawMessage(`{"sessions":[]}`), valid); got != nil {
		t.Fatalf("empty sessions returned %v", got)
	}
}
