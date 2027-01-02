package readmodel

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/history"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// TimelineFeedCap is how many of a to-do's feed items a read of its timeline takes, the newest: a to-do has a few
// hundred at most, and the cap keeps a runaway one's read bounded. A to-do past it serves the rounds that began within
// them (history.Window).
const TimelineFeedCap = 1000

// TimelineKinds are the kinds of feed items a timeline reads. An extension reads none of the answered cards, whose
// records hold what the owner typed into a card's fields.
func TimelineKinds(extension bool) []string {
	kinds := timelinewire.FeedKinds()
	if extension {
		kinds = slices.DeleteFunc(kinds, func(k string) bool { return k == timelinewire.FeedAnswered })
	}
	return kinds
}

// TimelineFeed are the feed items a timeline tells its rounds from: no notice, and nothing that only says which route a
// run took.
func TimelineFeed(items []assistantwire.FeedItem) []timelinewire.FeedItem {
	out := make([]timelinewire.FeedItem, 0, len(items))
	for _, it := range items {
		if it.Kind != assistantwire.FeedNotice && !feedwindow.IsCodexRouteFeed(it.ID, it.Kind, it.Ref, it.Body) {
			out = append(out, timelinewire.FeedItem{ID: it.ID, At: it.At, Kind: it.Kind, Body: it.Body})
		}
	}
	return out
}

// Timeline works a to-do's rounds out from what in holds and its stored decisions: all of them, or those that began
// within the newest TimelineFeedCap items when its feed reached the cap.
func Timeline(in timelinewire.Input, decisions []db.TodoDecisionRow) timelinewire.Derived {
	in.Decisions = make([]timelinewire.Decision, len(decisions))
	for i, d := range decisions {
		in.Decisions[i] = timelinewire.Decision{ID: d.ID, Question: d.Question, Choice: d.Choice, Reason: d.Reason, Source: d.Source, SourceMachine: d.SourceMachine, SourceSession: d.SourceSession, SourceMessage: d.SourceMessage, SupersededBy: d.SupersededBy, CreatedAt: d.CreatedAt}
	}
	if len(in.Feed) < TimelineFeedCap {
		return history.Derive(in)
	}
	return history.Window(in)
}

// NamesItsMachines says whether feed holds a receipt written before #10465, which names its computer by name only: the
// timeline then reads the computers' names.
func NamesItsMachines(feed []timelinewire.FeedItem) bool {
	return slices.ContainsFunc(feed, func(f timelinewire.FeedItem) bool {
		var b struct {
			State     string `json:"state"`
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
		}
		return f.Kind == timelinewire.FeedReceipt && json.Unmarshal(f.Body, &b) == nil && b.State != "failed" &&
			(b.MachineID == "" || b.SessionID == "")
	})
}
