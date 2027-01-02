package logicalhistory

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type cachedFeedHost struct {
	fakeHost
}

func (cachedFeedHost) Store() platform.Store { return nil }

// A rewound branch leaves out the Codex terminal notices earlier hubs stored, as the live conversation does.
func TestBranchFeedLeavesOutStoredCodexNotices(t *testing.T) {
	items := []assistantwire.FeedItem{
		{ID: "feed_codex_effort_01", Kind: "notice", Ref: "todo_1", Body: json.RawMessage(`{"text":"stored"}`)},
		{ID: "feed_other", Kind: "notice", Ref: "todo_1", Body: json.RawMessage(`{"text":"Moved to another computer."}`)},
	}
	c := New(cachedFeedHost{fakeHost: fakeHost{platformtest.NewBase(t)}},
		WithBranchFeed(func(string, []proto.FeedID) []assistantwire.FeedItem { return items }, nil, nil))
	got := c.branchFeedItems(t.Context(), "conv", []proto.FeedID{"feed_codex_effort_01", "feed_other"})
	if len(got) != 1 || got[0].ID != "feed_other" {
		t.Fatalf("branch feed %+v, want the other notice only", got)
	}
}
