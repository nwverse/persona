package assistant

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// The wiring of the queue of the owner's own words (internal/assistant/ownerwords, docs/assistant/owner-utterances.md):
// the service is its host, and the hooks where the manager learns of the owner's lines, deletes a conversation, prunes
// its work events and serves module ports call it. It holds no state, so the service has no field for it.
func (s *Service) ownerWords() ownerwords.Words { return ownerwords.New(s) }

// noteOwnerConversationLines keeps the owner's lines of a page the chat search index just stored for the conversation
// c (searchRead, under its write fence), named as the weekly review names it, within the work events' retention.
func (s *Service) noteOwnerConversationLines(ctx context.Context, c proto.Session, rows []db.SearchItemRow, items []proto.Item, now time.Time) {
	title := func() string { return conversationName(c, s.settings(ctx).Main) }
	s.ownerWords().ConversationLines(ctx, c, title, rows, items, now.Add(-workKeep))
}

// noteOwnerAgentUtterance keeps a message the owner's app sent the Agent ref (noteOwnerAgentInput) in a counted
// background write like the work event beside it, with the Agent's tab, directory and title when its node lists it;
// never one to a session of the health space.
func (s *Service) noteOwnerAgentUtterance(ref SessionRef, text, clientMsgID string, at time.Time) {
	send := utteranceadapt.Record{At: at, Machine: ref.MachineID, Session: ref.SessionID, Text: text}
	if c, ok := s.nodeSession(ref.MachineID, ref.SessionID); ok {
		if runSpace(c) == SpaceHealth {
			return
		}
		send.TabTitle, send.Directory, send.ConversationTitle = c.RenamableTabName(), c.Cwd, ownTitle(c)
	}
	words := s.ownerWords()
	s.startEventWrite(func() {
		ctx, cancel := context.WithTimeout(context.Background(), db.BackgroundWriteTimeout)
		defer cancel()
		words.AgentSend(ctx, send, clientMsgID)
	})
}

// OwnerUtterancesCommand is `assistant owner-utterances backfill …` (ownerwords.Command) on the built-in manager's
// database, found as the other assistant commands find it, and opened read-only for a dry run.
func OwnerUtterancesCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return ownerwords.Command(ctx, args, stdout, stderr, func(ctx context.Context, dryRun bool) (ownerwords.BackfillStore, func(), error) {
		cfg, err := readHubConfig()
		if err != nil {
			return nil, nil, err
		}
		url, err := builtinDatabaseNow(identity.HomeDir(), cfg.DatabaseURL)
		if err != nil {
			return nil, nil, err
		}
		var d *db.DB
		if dryRun {
			d, err = attachReadOnly(ctx, url, db.ManagerSet)
		} else {
			d, err = db.Attach(ctx, url, db.ManagerSet)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("the built-in manager's database %s: %w", db.DatabaseName(url), err)
		}
		return d, d.Close, nil
	})
}
