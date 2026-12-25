package logicalhistory

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The computer moves a cut to the first item of its segment. The branch goes on after the segment before it, as it was read, and is
// not kept at a wrong place when that was not read.
func TestACutAtASegmentsStartGoesOnAfterTheOneBefore(t *testing.T) {
	conv := &db.LogicalConversation{Segments: []logwire.Segment{{ID: "one", Ordinal: 1, State: "retired"}, {ID: "two", Ordinal: 2, State: "active"}}}
	first := proto.Item{ID: proto.SegmentItemID("two", "u2#0")}
	report := cutReport{Target: proto.ItemID(first.ID), Cut: &assistantwire.RewindReport{Items: []proto.Item{first}}}
	read := []proto.Item{{ID: "u1#0"}, {ID: "a1#0"}, first, {ID: proto.SegmentItemID("two", "a2#0")}}
	for _, tc := range []struct {
		name  string
		shown []proto.Item
		conv  *db.LogicalConversation
		want  proto.ItemID
		fails bool
	}{
		{name: "a later segment", shown: read, conv: conv, want: "a1#0"},
		{name: "nothing before it", shown: read[2:], conv: conv},
		{name: "not read back to it", shown: make([]proto.Item, branchSnapshotPageLimit*branchSnapshotMaxPages), conv: conv, fails: true},
		{name: "one segment", shown: read, conv: &db.LogicalConversation{Segments: []logwire.Segment{{ID: "two", Ordinal: 1, State: "active"}}}},
		{name: "no segments", shown: read},
	} {
		got, err := reallyCut(rewoundBranch{anchor: "stale"}, tc.shown, tc.conv, report)
		if (err != nil) != tc.fails || !tc.fails && got.anchor != tc.want {
			t.Errorf("%s: after %q, %v", tc.name, got.anchor, err)
		}
	}
}
