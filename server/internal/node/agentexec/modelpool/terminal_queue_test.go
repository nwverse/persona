package modelpool

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestQueuedModelRestStatuses(t *testing.T) {
	for status, want := range map[string]bool{
		proto.StatusIdle: true, proto.StatusDone: true, proto.StatusInterrupted: true,
		proto.StatusWorking: false, proto.StatusBlocked: false, proto.StatusUnknown: false,
		proto.StatusOffline: false, "needs_you": false, "starting": false, "": false,
	} {
		if got := ModelAtRest(status); got != want {
			t.Errorf("ModelAtRest(%q) = %v, want %v", status, got, want)
		}
	}
}

func TestErrRestartProcessUnknownCopyDoesNotTellUserToWait(t *testing.T) {
	lower := strings.ToLower(ErrRestartProcessUnknown.Error())
	if strings.Contains(lower, "answered") || strings.Contains(lower, "wait for") {
		t.Fatalf("ErrRestartProcessUnknown still tells user to wait: %q", ErrRestartProcessUnknown.Error())
	}
}
