package assistant

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// The wiring of the queue of the owner's own words (internal/assistant/ownerwords, docs/assistant/owner-utterances.md):
// the service hands it its database and log (ownerWordsHost) and calls it where the manager learns of the owner's
// lines, deletes a conversation, prunes its work events, serves module ports and runs `assistant owner-utterances`.

// ownerWordsHost is what the queue reads of the service.
type ownerWordsHost struct{ s *Service }

func (h ownerWordsHost) Store() ownerwords.Store {
	st, _ := h.s.store().(ownerwords.Store)
	return st
}

func (h ownerWordsHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

// ownerWords is the queue over this service; it holds no state of its own.
func (s *Service) ownerWords() ownerwords.Words { return ownerwords.New(ownerWordsHost{s: s}) }

// noteOwnerConversationLines keeps the owner's lines of a page the chat search index just stored for the conversation
// c (searchRead, under its write fence), named as the weekly review names it, within the work events' retention.
func (s *Service) noteOwnerConversationLines(ctx context.Context, c proto.Session, rows []db.SearchItemRow, items []proto.Item, now time.Time) {
	title := func() string { return conversationName(c, s.settings(ctx).Main) }
	s.ownerWords().ConversationLines(ctx, c, title, rows, items, now.Add(-workKeep))
}

// noteOwnerAgentUtterance keeps a message the owner's app sent the Agent ref, as noteOwnerAgentInput recorded it, in a
// counted background write like the work event beside it. A session of the health space is left out; the Agent's tab,
// directory and title are read off its node's list when it is there.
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

// dropOwnerUtterances deletes the lines the queue kept from a conversation the owner deleted.
func (s *Service) dropOwnerUtterances(ctx context.Context, machine, session string) error {
	ctx, cancel := context.WithTimeout(ctx, searchCallTimeout)
	defer cancel()
	return s.ownerWords().DropConversation(ctx, machine, session)
}

// pruneOwnerUtterances deletes the lines older than the work events' retention, in the same pass.
func (s *Service) pruneOwnerUtterances(ctx context.Context, now time.Time) {
	s.ownerWords().Prune(ctx, now.Add(-workKeep))
}

// OwnerUtterancesCommand is `personad assistant owner-utterances backfill --since T --until T [--dry-run] [--sample
// N]` (ownerwords.Command) against the built-in manager's database, found as the other assistant commands find it:
// read-only for a dry run (which needs no owner_utterances table yet), else for writing into the table a build with the
// queue made.
func OwnerUtterancesCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	open := func(ctx context.Context, dryRun bool) (ownerwords.BackfillStore, func(), error) {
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
		if !dryRun {
			tables, err := d.Tables(ctx)
			if err == nil && !slices.Contains(tables, "owner_utterances") {
				err = fmt.Errorf("it has no owner_utterances yet: run a build with the queue first")
			}
			if err != nil {
				d.Close()
				return nil, nil, fmt.Errorf("the built-in manager's database %s: %w", db.DatabaseName(url), err)
			}
		}
		return d, d.Close, nil
	}
	return ownerwords.Command(ctx, args, stdout, stderr, open)
}
