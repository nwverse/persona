package codexstart

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A thread is unused only when all of its rollout was read and says so.
func TestUnusedNeedsAWholeRolloutWithoutAMessageOrATurn(t *testing.T) {
	const meta, settings = `{"type":"session_meta","payload":{"id":"t"}}`, `{"type":"event_msg","payload":{"type":"thread_settings_applied"}}`
	for _, tc := range []struct {
		name, rollout string
		want          bool
	}{
		{"just made", meta + "\n", true},
		{"its settings applied", meta + "\n" + settings + "\n", true},
		{"a turn began", meta + "\n" + `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n", false},
		{"a message", meta + "\n" + `{"type":"response_item","payload":{"type":"message","role":"user"}}` + "\n", false},
		{"a turn's context alone", meta + "\n" + `{"type":"turn_context","payload":{}}` + "\n", false},
		{"a line that nobody knows", meta + "\n" + `{"type":"something_new"}` + "\n", false},
		{"cut off", meta + "\n" + `{"type":"event_`, false},
		{"not written yet", "", false},
		{"settings without a thread", settings + "\n", false},
	} {
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		if err := os.WriteFile(path, []byte(tc.rollout), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Unused(path, nil); got != tc.want {
			t.Errorf("%s: unused %v", tc.name, got)
		}
	}
	if Unused(filepath.Join(t.TempDir(), "gone.jsonl"), nil) || Unused("", nil) {
		t.Error("a rollout that is not there tells that nobody used the thread")
	}
}

// Codex says that a thread has a turn, or that it never had a message; anything else is no word that it is unused.
func TestHasTurnUnlessCodexSaysNot(t *testing.T) {
	refusal := errors.New("thread is not materialized yet")
	for _, tc := range []struct {
		name, reply string
		err         error
		want        bool
	}{
		{"a turn", `{"data":[{"id":"turn-1","status":"completed"}]}`, nil, true},
		{"none", `{"data":[]}`, nil, false},
		{"refused before the first message", `{}`, refusal, false},
		{"no answer", `{}`, context.DeadlineExceeded, true},
	} {
		got := HasTurn("thread-1", func(_ context.Context, method string, params, reply any) error {
			if p, err := json.Marshal(params); err != nil || method != "thread/turns/list" || string(p) != `{"threadId":"thread-1","limit":1}` {
				t.Fatalf("%s: asked %s %s, %v", tc.name, method, p, err)
			}
			return errors.Join(json.Unmarshal([]byte(tc.reply), reply), tc.err)
		}, func(err error) bool { return errors.Is(err, refusal) })
		if got != tc.want {
			t.Errorf("%s: a turn %v", tc.name, got)
		}
	}
}
