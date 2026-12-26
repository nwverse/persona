package launcherlist

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// checkHost reads the list as the models do: through the check that the read belongs to, as of the cache's generation.
type checkHost struct {
	*fakeHost
	cache *Cache
	after time.Duration
}

func (h checkHost) Fetch(ctx context.Context, machine, _ string, _ bool) (json.RawMessage, error) {
	send := func(ctx context.Context, _, _ string, _, out any) error {
		name := h.name
		h.calls.Add(1)
		select {
		case <-time.After(h.after):
		case <-ctx.Done():
			return ctx.Err()
		}
		return json.Unmarshal([]byte(`{"launchers":[{"name":"`+name+`"}]}`), out)
	}
	var raw json.RawMessage
	ctx = platform.AsOf(ctx, func() string { return strconv.FormatUint(h.cache.Generation(machine), 10) })
	if asked, err := platform.Ask(ctx, machine, assistantwire.DeviceLaunchersList, nil, &raw, send); asked {
		return raw, err
	}
	return raw, send(ctx, "", "", nil, &raw)
}

// A check of a Start card gives up a slow list in its own time. Someone who joined the read gets it all the same, the
// check's failure is not remembered for them, and a list that is there is found even when the check's time is over.
func TestACheckReadsInItsOwnTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Cache
		h := checkHost{&fakeHost{name: "one"}, &c, 4 * time.Second}
		var q platform.Questions
		check := platform.WithQuestions(t.Context(), &q, time.Second, time.Second)
		start := time.Now()
		joined := make(chan testRead, 1)
		gaveUp := make(chan struct{})
		go func() {
			<-time.After(500 * time.Millisecond)
			joined <- read(t.Context(), &c, h)
		}()
		go func() {
			defer close(gaveUp)
			if r := read(check, &c, h); r.err == nil || time.Since(start) != time.Second {
				t.Errorf("%v after %s", r.err, time.Since(start))
			}
		}()
		<-gaveUp
		(<-joined).want(t, "one")
		if time.Since(start) != 4*time.Second || h.calls.Load() != 1 {
			t.Errorf("the other reader waited %s, %d reads", time.Since(start), h.calls.Load())
		}
		read(check, &c, h).want(t, "one")
	})
}

// A list that was dropped does not come back through a check that read it before.
func TestACheckDoesNotBringBackADroppedList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Cache
		h := checkHost{&fakeHost{name: "old"}, &c, 0}
		var q platform.Questions
		check := platform.WithQuestions(t.Context(), &q, time.Minute, time.Second)
		read(check, &c, h).want(t, "old")
		h.name = "new"
		c.Invalidate("server")
		read(check, &c, h).want(t, "new")
		read(t.Context(), &c, h).want(t, "new")
	})
}
