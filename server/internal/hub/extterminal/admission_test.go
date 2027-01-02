package extterminal

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWatchSubscriptionNeverTakesControl(t *testing.T) {
	control, takeover := new(int), true
	var refused, watch int
	subscribe := func(pane bool) bool {
		return AdmitSubscription(false, pane, "m", "s", &control, &takeover, func(proto.TerminalErrorEvent) { refused++ }, func() { watch++ })
	}
	if !subscribe(false) || control != nil || takeover || watch != 1 || refused != 0 {
		t.Fatal("control request was not reduced to viewing")
	}
	if subscribe(true) || refused != 1 {
		t.Fatal("pane subscription admitted")
	}
}
