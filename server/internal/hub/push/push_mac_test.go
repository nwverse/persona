package push

import (
	"slices"
	"sort"
	"testing"
)

// pushedTo waits for n APNs calls after the first skip ones, then for every push still on its way, and
// returns their tokens, sorted.
func pushedTo(t *testing.T, h *desk, f *fakeAPNs, skip, n int) []string {
	t.Helper()
	got := f.calls(t, skip+n)
	h.push.sends.Wait()
	f.mu.Lock()
	got = append(got[:0:0], f.got...)
	f.mu.Unlock()
	var out []string
	for _, c := range got[skip:] {
		out = append(out, c.Token)
	}
	sort.Strings(out)
	return out
}

func same(a []string, b ...string) bool { return slices.Equal(a, b) }

// The silent wake push is for the phone_* tools, which run on the iPhone: never to a Mac.
func TestWakeGoesToPhonesOnly(t *testing.T) {
	h, f := macHub(t)
	h.push.WakeDevices("tool", map[string]bool{"phone": true, "mac": true})
	if got := pushedTo(t, h, f, 0, 1); !same(got, "devtok") {
		t.Fatalf("wake went to %v", got)
	}
	if c := f.calls(t, 1)[0]; c.Type != "background" {
		t.Fatalf("wake pushed as %q", c.Type)
	}
}
