package proto

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestWaitingQueued(t *testing.T) {
	written := func(at ...int) *SessionHierarchy { return &SessionHierarchy{QueuedUnconfirmed: at} }
	for _, tc := range []struct {
		name    string
		queued  []string
		relayed uint16
		h       *SessionHierarchy
		want    []string
	}{
		{name: "empty"},
		{name: "waiting", queued: []string{"a", "b"}, want: []string{"a", "b"}},
		{name: "written, not confirmed", queued: []string{"a"}, h: written(0)},
		{name: "one written, one waiting", queued: []string{"a", "b"}, h: written(0), want: []string{"b"}},
		{name: "positions outside the runtime's own part", queued: []string{"a", "relayed"}, relayed: 1, h: written(0, 0, 1, 7, -1)},
		{name: "relayed only", queued: []string{"relayed"}, relayed: 1},
		{name: "list cut away", relayed: 3, h: written(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WaitingQueued(Session{Queued: tc.queued, QueuedRelayed: tc.relayed, Hierarchy: tc.h}); !slices.Equal(got, tc.want) {
				t.Errorf("WaitingQueued = %q, want %q", got, tc.want)
			}
		})
	}
}

// Whatever the row says, a message that still waits is listed, in order, and one already written never is.
func TestWaitingQueuedProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		queued := rapid.SliceOfN(rapid.StringN(0, 3, -1), 0, 6).Draw(t, "queued")
		relayed := rapid.Uint16Range(0, 8).Draw(t, "relayed")
		written := rapid.SliceOfN(rapid.IntRange(-2, 8), 0, 8).Draw(t, "written")
		before := slices.Clone(queued)
		own := queued[:max(0, len(queued)-int(relayed))]
		var want []string
		for i, text := range own {
			if !slices.Contains(written, i) {
				want = append(want, text)
			}
		}
		s := Session{Queued: queued, QueuedRelayed: relayed, Hierarchy: &SessionHierarchy{QueuedUnconfirmed: written}}
		if got := WaitingQueued(s); !slices.Equal(got, want) {
			t.Fatalf("WaitingQueued = %q, want %q of the runtime's own %q", got, want, own)
		}
		if !slices.Equal(queued, before) {
			t.Fatalf("the row's queue changed from %q to %q", before, queued)
		}
		s.Hierarchy = nil
		if got := WaitingQueued(s); !slices.Equal(got, own) {
			t.Fatalf("with nothing unconfirmed %q wait, want all of %q", got, own)
		}
	})
}
