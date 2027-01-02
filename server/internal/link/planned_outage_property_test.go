package link

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPlannedOutageStateTransitionsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var state plannedOutageState
		now := time.Unix(0, 0)
		errors := []error{
			&httpError{status: http.StatusServiceUnavailable, code: assistantwire.CodeAssistantOffline},
			&httpError{status: http.StatusNotFound},
			&httpError{status: http.StatusInternalServerError},
			&proxyError{status: http.StatusServiceUnavailable, key: "entry_no_hub"},
			&proxyError{status: http.StatusProxyAuthRequired, key: "proxy_rejected"},
			errors.Join(
				&httpError{status: http.StatusNotFound},
				&httpError{status: http.StatusServiceUnavailable, code: assistantwire.CodeAssistantOffline},
			),
			errPin,
		}
		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for range steps {
			event := rapid.IntRange(0, 4).Draw(rt, "event")
			switch event {
			case 0:
				state.begin(now)
			case 1:
				state.ensure(now)
			case 2:
				state.reset()
			case 3:
				err := rapid.SampledFrom(errors).Draw(rt, "error")
				if state.active && !managerOffline(err) && !state.relevant(err) {
					state.reset()
				}
			case 4:
				now = now.Add(time.Duration(rapid.IntRange(0, 20).Draw(rt, "minutes")) * time.Minute)
			}

			if !state.active {
				if !state.since.IsZero() {
					t.Fatalf("inactive outage retained since %s", state.since)
				}
				continue
			}
			if state.since.IsZero() {
				t.Fatal("active outage has no start time")
			}
			elapsed := now.Sub(state.since)
			if expired := state.expired(now); expired != (elapsed >= plannedOutageMax) {
				t.Fatalf("expired=%v for elapsed %s, max %s", expired, elapsed, plannedOutageMax)
			}
		}
	})
}
