package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's side of a logical conversation's history and a conversation's branches (logical_history.go,
// conversation_branches.go): what they read of the rest of the assistant, each in the words they use it in, so they
// name no type of the root's settings, tasks or physical calls.

// historyRefusal is a logical conversation's refusal with its code.
func (s *Service) historyRefusal(ctx context.Context, code string) error {
	return logicalRefusal(ctx, code)
}

// historyMissingTranscript says whether err is a machine's answer that the session has no transcript.
func (s *Service) historyMissingTranscript(err error) bool { return isMissingTranscriptErr(err) }

// logicalHandoffJSON is the main conversation's handoff of a logical conversation, bounded as a switch bounds it:
// the summary its source stored, its last turns and whether a part of them is missing.
func (s *Service) logicalHandoffJSON(summary string, recent []prompts.HandoffTurn, partial bool) (json.RawMessage, error) {
	h := mainHandoff{Summary: summary, Partial: partial}
	for _, t := range recent {
		h.Recent = append(h.Recent, struct {
			Role string `json:"role"`
			Text string `json:"text"`
		}{t.Role, t.Text})
	}
	return json.Marshal(boundLogicalHandoff(h))
}

// branchIsMain says whether machine's session sid is the main conversation (machine "": on any machine).
func (s *Service) branchIsMain(ctx context.Context, machine, sid string) bool {
	cfg := s.settings(ctx)
	return sid == cfg.Main && (machine == "" || machine == cfg.mainRouteMachine())
}

// readOnlyLogicalPhysical reads one physical source of a logical conversation on machine.
func (s *Service) readOnlyLogicalPhysical(ctx context.Context, machine, method string, params any) (json.RawMessage, error) {
	return s.logicalPhysical(readOnlyPhysical(ctx), machine, method, params)
}

// logicalRewindCall hands a rewind to the logical conversation machine's call names, through its own transport;
// false when the call is not a logical conversation's.
func (s *Service) logicalRewindCall(ctx context.Context, machine string, call devicewire.NodeCall) (json.RawMessage, bool, error) {
	return s.logicalCall(context.WithValue(ctx, logicalTransportKey{}, call), machine, call.Method, call.Params)
}

// presentBranchFeed makes a branch's feed cards what the feed shows: each card as it is presented (a task's notice
// read), then settled and filed, in place.
func (s *Service) presentBranchFeed(ctx context.Context, items []FeedItem) {
	for i, item := range items {
		items[i] = s.presentFeedItem(ctx, readTaskNotice(item), nil)
	}
	s.settleCards(ctx, items)
	s.fileCards(ctx, items)
}

// branchCachedFeed is the conversation's cards with these ids in the feed the assistant keeps without a database,
// copied out of it, in the order it keeps them.
func (s *Service) branchCachedFeed(conversation string, ids []proto.FeedID) []FeedItem {
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[string(id)] = true
	}
	var items []FeedItem
	s.tasks.mu.Lock()
	for _, it := range s.tasks.feed[conversation] {
		if want[it.ID] {
			items = append(items, it)
		}
	}
	s.tasks.mu.Unlock()
	return items
}

// markHistoryDirtyForRewind tells durable history that machine's session sid changed by a rewind, and wakes its sweep.
func (s *Service) markHistoryDirtyForRewind(machine, sid string) {
	s.historyChanged(machine, sid)
	s.historyWake()
}
