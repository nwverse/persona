package assistant

import (
	"bufio"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestScanCodexJSONLinesSkipsBannersAndStopsOnOverlongLine(t *testing.T) {
	input := strings.Join([]string{
		"",
		"Welcome to zsh",
		"  leading space banner",
		`{"method":"turn/started","params":{"turn":{"id":"t1"}}}`,
		"plain banner line",
		`{"id":7,"result":{"ok":true}}`,
	}, "\n") + "\n"

	var got []string
	if err := ScanCodexJSONLines(strings.NewReader(input), 1024, func(line []byte) {
		got = append(got, string(line))
	}); err != nil {
		t.Fatalf("ScanCodexJSONLines unexpected err: %v", err)
	}
	if len(got) != 2 || got[0] != `{"method":"turn/started","params":{"turn":{"id":"t1"}}}` || got[1] != `{"id":7,"result":{"ok":true}}` {
		t.Fatalf("got lines = %q, want 2 JSON lines", got)
	}

	overlong := "{" + strings.Repeat("a", 256) + "}\n"
	var seen int
	err := ScanCodexJSONLines(strings.NewReader(overlong), 128, func([]byte) { seen++ })
	if !errors.Is(err, bufio.ErrTooLong) {
		t.Fatalf("overlong line err = %v, want bufio.ErrTooLong", err)
	}
	if seen != 0 {
		t.Fatalf("overlong line delivered %d frames, want 0", seen)
	}
}

func TestCodexNotificationActivityAndThreadPredicates(t *testing.T) {
	cases := []struct {
		method string
		hasID  bool
		want   bool
	}{
		{"", true, false},
		{"", false, false},
		{"deprecationNotice", false, false},
		{"deprecationNotice", true, true},
		{"item/agentMessage/delta", false, true},
		{"item/commandExecution/requestApproval", true, true},
	}
	for _, tc := range cases {
		if got := CodexMethodNotesActivity(tc.method, tc.hasID); got != tc.want {
			t.Errorf("CodexMethodNotesActivity(%q, %v) = %v, want %v", tc.method, tc.hasID, got, tc.want)
		}
	}

	ev, ok := ParseW123CodexNotification(json.RawMessage(`{"threadId":"th-1","turnId":"top-turn","turn":{"id":"obj-turn","status":"completed"}}`))
	if !ok {
		t.Fatal("ParseW123CodexNotification failed")
	}
	if got := CodexNotificationActivityTurn("turn/completed", ev); got != "obj-turn" {
		t.Fatalf("turn/completed activity turn = %q, want obj-turn", got)
	}
	if got := CodexNotificationActivityTurn("item/agentMessage/delta", ev); got != "top-turn" {
		t.Fatalf("delta activity turn = %q, want top-turn", got)
	}

	if !CodexThreadMatches("", "th-1") || !CodexThreadMatches("th-1", "") || !CodexThreadMatches("th-1", "th-1") {
		t.Fatal("matching or empty threads must be accepted")
	}
	if CodexThreadMatches("subagent-thread", "th-1") {
		t.Fatal("subagent thread must not match main thread")
	}

	if !CodexTurnStartedRevivesEnded("turn-1", "turn-1") {
		t.Fatal("same ended turn must be rejected as revival")
	}
	if CodexTurnStartedRevivesEnded("turn-2", "turn-1") || CodexTurnStartedRevivesEnded("", "") {
		t.Fatal("different or empty turn IDs must not be treated as ended revival")
	}
}

func TestCodexTurnFailureAndFailureKinds(t *testing.T) {
	if f, k, msf := W123CodexTurnFailure("interrupted", json.RawMessage(`{"message":"cancelled"}`)); f != "" || k != "" || msf {
		t.Fatalf("interrupted turn produced failure: (%q, %q, %v)", f, k, msf)
	}
	if f, _, _ := W123CodexTurnFailure("failed", nil); f == "" {
		t.Fatal("failed turn without turn.error must produce generic failure")
	}
	if f, _, _ := W123CodexTurnFailure("completed", nil); f != "" {
		t.Fatalf("completed turn without error produced %q", f)
	}

	kinds, eff := W123CodexFailureKinds("", true, "model_service_failure")
	if len(kinds) != 2 || kinds[1] != "model_service_failure" || eff != proto.TurnErrorTransient {
		t.Fatalf("service failure kinds = %v, eff = %q", kinds, eff)
	}
	kinds, eff = W123CodexFailureKinds(proto.TurnErrorUsageLimit, true, "model_service_failure")
	if len(kinds) != 2 || eff != proto.TurnErrorUsageLimit {
		t.Fatalf("usage limit kind must not downgrade to transient: kinds=%v eff=%q", kinds, eff)
	}
	kinds, eff = W123CodexFailureKinds(proto.TurnErrorUser, true, "model_service_failure")
	if len(kinds) != 2 || eff != proto.TurnErrorUser {
		t.Fatalf("user kind must not downgrade to transient: kinds=%v eff=%q", kinds, eff)
	}
}
