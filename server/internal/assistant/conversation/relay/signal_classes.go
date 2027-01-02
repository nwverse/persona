package relay

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// ClassesOf is when each signal of a supervision message was raised, by the name of its custody class, as the
// availability metrics record it.
func ClassesOf(list []supervisequeue.Signal) map[string][]time.Time {
	out := map[string][]time.Time{}
	for _, g := range list {
		name := "notice"
		switch SignalClass(g) {
		case custody.ClassReturn():
			name = "return"
		case custody.ClassDecision():
			name = "decision"
		}
		out[name] = append(out[name], g.At)
	}
	return out
}
