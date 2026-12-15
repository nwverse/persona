package nodekit

import (
	"errors"
	"testing"
)

func TestRuntimeInterruptParams(t *testing.T) {
	if got := InterruptParams("agy-1", true); got["session_id"] != "agy-1" || got["interactive"] != true {
		t.Fatalf("interactive params = %v", got)
	}
	if got := InterruptParams("agy-1", false); got["session_id"] != "agy-1" || got["interactive"] != false {
		t.Fatalf("programmatic params = %v", got)
	}
}

func TestRuntimeInterruptAnswer(t *testing.T) {
	if got := InterruptAnswer(errors.New("no runtime"), false); got != nil {
		t.Fatalf("error answer = %v, want nil", got)
	}
	settled, ok := InterruptAnswer(nil, true).(map[string]any)
	if !ok || settled["ok"] != true || settled["settled"] != true || settled["state"] != nil {
		t.Fatalf("settled answer = %v", settled)
	}
	cancelling, ok := InterruptAnswer(nil, false).(map[string]any)
	if !ok || cancelling["ok"] != true || cancelling["state"] != "cancelling" || cancelling["settled"] != nil {
		t.Fatalf("cancelling answer = %v", cancelling)
	}
}
