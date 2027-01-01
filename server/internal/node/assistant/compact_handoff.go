package assistant

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/compaction"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// HandoffPageLimit is how many messages the handoff reads from a
// transcript page or runtime item page.
const HandoffPageLimit = 400

// compactGoneMessage is the refusal shown when a handoff target has
// no transcript path. The literal stays byte-identical to the root message.
const compactGoneMessage = "\u8fd9\u4e2a\u5bf9\u8bdd\u7684\u8bb0\u5f55\u5df2\u7ecf\u4e0d\u5728\u4e86"

// FileHandoff reads what a new main conversation should know of
// conversation id (docs/assistant/assistant.md "New main chat"): the latest
// compaction summary and the messages after it, the newest last. Without the
// recent messages of its background rounds when skipBackground
// (assistant.main_handoff_skips_background).
func FileHandoff(d CompactSource, id, path string, skipBackground, summaryOnly bool) (sessionassistant.Handoff, error) {
	if path == "" {
		return sessionassistant.Handoff{}, Refusal("gone", compactGoneMessage, "")
	}
	r, err := os.Open(path)
	if err != nil {
		return sessionassistant.Handoff{}, err
	}
	summary, at := compaction.LastSummary(r)
	_ = r.Close()
	handoff := sessionassistant.Handoff{Summary: textfmt.ClipHandoffSummaryBytes(summary, textfmt.HandoffSummaryMaxBytes)}
	if summaryOnly {
		return handoff, nil
	}
	f, err := d.Transcript(id)
	if err != nil {
		return sessionassistant.Handoff{}, err
	}
	_ = d.Refresh(id, f)
	page, _, _ := f.Page(0, HandoffPageLimit)
	handoff.Recent = sessionassistant.RecentTurns(page, at, skipBackground)
	return handoff, nil
}

func ReadHandoffItems(ctx context.Context, peer *rpc.Peer, id string, summaryOnly bool) ([]proto.Item, error) {
	if summaryOnly {
		return nil, nil
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	args := struct {
		SessionID string `json:"session_id"`
		Limit     int    `json:"limit"`
	}{id, HandoffPageLimit}
	err := peer.Call(ctx, "session.items", args, &page)
	return page.Items, err
}

// RuntimeHandoff keeps the items after the latest local checkpoint.
func RuntimeHandoff(items []proto.Item, h CompactHistory, skipBackground, summaryOnly bool) sessionassistant.Handoff {
	var handoff sessionassistant.Handoff
	if h != nil {
		handoff.Summary = textfmt.ClipHandoffSummaryBytes(h.CheckpointSummary(), textfmt.HandoffSummaryMaxBytes)
	}
	if summaryOnly {
		return handoff
	}
	var after int
	if handoff.Summary != "" {
		after = h.CheckpointSeq()
		if h.CheckpointSeqLatest() {
			for _, it := range items {
				if it.Compact != nil || (it.Kind == proto.KindNotice && it.Text == transcript.CompactedNotice) {
					after = max(after, it.Seq)
				}
			}
		}
	}
	handoff.Recent = sessionassistant.RecentTurns(items, after, skipBackground)
	return handoff
}

type CompactHistory interface {
	CheckpointSummary() string
	CheckpointSeq() int
	CheckpointSeqLatest() bool
}

// HandoffReference reports only an existing regular file, never its contents.
func HandoffReference(native, path string) (string, string) {
	if path == "" {
		return native, ""
	}
	f, err := os.Open(path)
	if err != nil {
		return native, ""
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return native, ""
	}
	return native, path
}
