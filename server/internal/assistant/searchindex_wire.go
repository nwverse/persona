package assistant

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/aisearch"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The chat search index's side of the root package: what the index reads of the conversations, the deletion ledger,
// the settings and the owner's words, each as narrow as the index needs it, and the names the rest of the package
// keeps.

// searchKey is one conversation, by its computer and its id. Durable history's dirty mark (durablehistory_wire.go,
// which supervise_owner_result.go reads) and the root's test fakes key their books by it.
type searchKey struct{ machine, session string }

// searchTitleOf is a conversation's title as the search shows it (investigation_findings.go reads it).
func searchTitleOf(c proto.Session, main string) string { return aisearch.SessionTitle(c, main) }

// searchConversationList is "All chats"' conversations, the archived ones too, and the main conversation's id.
func (s *Service) searchConversationList(ctx context.Context) ([]proto.Session, string) {
	return s.conversations(ctx, true, "")
}

// searchFence is the read side of conversationWrites: the index holds it across a write of a conversation's rows and
// across an answer's deletion check, so that a deletion cannot land in between.
func (s *Service) searchFence() sync.Locker { return s.conversationWrites.RLocker() }

// searchDeleted says whether the deletion ledger holds a conversation.
func (s *Service) searchDeleted(ctx context.Context, machine, id string) (bool, error) {
	_, deleted, err := s.deletedConversation(ctx, machine, id)
	return deleted, err
}

// searchDeletionLedger reads the cached deletion ledger once and answers from it whether a conversation is deleted
// under any of its computer's names; nil when nothing is deleted or the ledger cannot be read.
func (s *Service) searchDeletionLedger(ctx context.Context) func(machine, session string) bool {
	rows, err := s.deletedConversationsSnapshot(ctx)
	if err != nil || len(rows) == 0 {
		return nil
	}
	aliasesByMachine := map[string][]string{}
	return func(machine, session string) bool {
		aliases, ok := aliasesByMachine[machine]
		if !ok {
			aliases = s.physicalAliases(machine)
			aliasesByMachine[machine] = aliases
		}
		for _, alias := range aliases {
			if _, found := lookupRuntimeListID(rows, alias, session); found {
				return true
			}
		}
		return false
	}
}

// searchDurable says whether the store is a database the to-dos are kept in (todoDB): only such a store keeps the
// index.
func (s *Service) searchDurable() bool { return s.todoDB() != nil }

// searchMachineID is the assistant's own computer, which a conversation listed without one runs on.
func (s *Service) searchMachineID(ctx context.Context) string { return s.settings(ctx).MachineID }

// searchOwnerLines hands the owner's words among the rows the index just wrote of conversation c to their queue
// (ownerwords), under the same fence, with the conversation's name as the list shows it.
func (s *Service) searchOwnerLines(ctx context.Context, c proto.Session, rows []db.SearchItemRow, items []proto.Item) {
	s.ownerWords().ConversationLines(ctx, c, func() string { return conversationName(c, s.settings(ctx).Main) }, rows, items, time.Now().Add(-workKeep))
}
