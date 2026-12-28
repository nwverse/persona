package recordinghost

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTargetResolutionDefaultAndExternal(t *testing.T) {
	// Empty ref is the built-in default and stays unpinned.
	s := New("", "", WithMeetingChoice(func(context.Context) (assistantwire.MeetingTranscriptionChoice, bool) {
		return assistantwire.MeetingTranscriptionChoice{}, true
	}))
	ref, pin, err := s.currentTarget(context.Background())
	if err != nil || ref != "" || pin != "" {
		t.Fatalf("default ref = %q/%q err=%v, want empty/empty/nil", ref, pin, err)
	}
	// An external ref without an authoritative target fails closed.
	s = New("", "", WithMeetingChoice(func(context.Context) (assistantwire.MeetingTranscriptionChoice, bool) {
		return assistantwire.MeetingTranscriptionChoice{Extension: "ghost/ghost"}, true
	}))
	if _, _, err := s.currentTarget(context.Background()); !errors.Is(err, ErrBridgeTargetUnavailable) {
		t.Fatalf("external ref err = %v, want ErrBridgeTargetUnavailable", err)
	}
	// A wired authoritative resolver wins over the assistant fallback.
	s = New("", "", WithTarget(func(context.Context) (string, string, error) { return "tx/tx", "pin", nil }))
	ref, pin, err = s.currentTarget(context.Background())
	if err != nil || ref != "tx/tx" || pin != "pin" {
		t.Fatalf("authoritative target = %q/%q err=%v", ref, pin, err)
	}
}
