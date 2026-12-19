package peer

import (
	"testing"
	"time"
)

// TestW10C1EffortPollChangePinsTimeOnly updates the effort observation only
// when the level changes or a newer millisecond stamp arrives; a repeat poll
// with the same level/stamp must not rebuild the list notification.
func TestW10C1EffortPollChangePinsTimeOnly(t *testing.T) {
	var r PluginRegistry
	now := time.Unix(1_700_000_000, 0)
	poll := func(level string, at int64) bool {
		_, _, _, _, changed := r.Polled("s1", 1, "", "", PluginCaps{}, false, false, PluginEffort{Level: level, AtMS: at}, now)
		return changed
	}
	if !poll("high", 1) || poll("high", 2) || !poll("low", 3) {
		t.Fatal("expected a list notification only for a new or changed level")
	}
	observed, _ := r.ObservedEffort("s1", now)
	if observed.Level != "low" || observed.AtMS != 3 {
		t.Fatalf("last observation: %+v", observed)
	}
}

// TestW10C1PluginLineSeen pins the transcript-origin classifier the node
// forwards to: a plugin asUser line and a queue-operation enqueue count;
// delivered-as-message echoes, other plugins, meta peer lines and dequeues do
// not.
func TestW10C1PluginLineSeen(t *testing.T) {
	const needle = "merge it"
	for _, c := range []struct {
		line string
		want bool
	}{
		{`{"type":"user","message":{"role":"user","content":"merge it now"},"origin":{"kind":"plugin","name":"persona","asUser":true}}`, true},
		{`{"type":"user","message":{"role":"user","content":"The persona plugin sent a message:\nmerge it"},"origin":{"kind":"plugin","name":"persona"}}`, false},
		{`{"type":"user","message":{"role":"user","content":"merge it"},"origin":{"kind":"plugin","name":"other","asUser":true}}`, false},
		{`{"type":"user","message":{"role":"user","content":"merge it"},"isMeta":true,"origin":{"kind":"peer","name":"Persona"}}`, false},
		{`{"type":"queue-operation","operation":"enqueue","content":"merge it"}`, true},
		{`{"type":"queue-operation","operation":"dequeue","content":"merge it"}`, false},
		{`{"type":"user","message":{"role":"user","content":"something else"},"origin":{"kind":"plugin","name":"persona","asUser":true}}`, false},
	} {
		if got := PluginLineSeen([]byte(c.line), needle); got != c.want {
			t.Errorf("%s: %v", c.line, got)
		}
	}
}

// TestW10C1IsHTTPRequestLine keeps the request-line detector strict: only a
// method token followed by whitespace and an HTTP version counts.
func TestW10C1IsHTTPRequestLine(t *testing.T) {
	for line, want := range map[string]bool{
		"POST /claude-plugin/v1/poll HTTP/1.1\r\n": true,
		"GET / HTTP/1.1\r\n":                       true,
		`{"kind":"ping"}` + "\n":                   false,
		"POSTAL\n":                                 false,
	} {
		if IsHTTPRequestLine([]byte(line)) != want {
			t.Errorf("%q", line)
		}
	}
}
