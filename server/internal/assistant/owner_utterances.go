package assistant

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
	"golang.org/x/text/unicode/norm"
)

// The owner's own words as a queue (docs/assistant/owner-utterances.md, #22402; the design is
// docs/design/proposals/owner-utterances.md): each line the owner wrote is kept once, the moment the manager learns of
// it, as a pending row of owner_utterances for a triage to sort later. Who wrote a line is not judged here: the two
// writers keep exactly what the rules already on main keep as the owner's words, and nothing else.
//
//   - A user line of a Persona conversation, when the chat search index reads it (searchRead) and keeps it as the
//     owner's words (chatsearch.IndexText: not another session's, not Persona's own message to the model, not one it
//     delivered for someone else), and the weekly review would read it too (ownerWordsLine: no command, nothing
//     injected). The index's conversations leave out the health space.
//   - A message the owner's own app sent an Agent, when noteOwnerAgentInput records it (the hub's app route from one of
//     the owner's paired devices; no command, nothing carrying someone else's provenance).
//
// The text is masked for likely secrets (transcript.SanitizeShareText, the sharing scrubber) and clipped before it is
// stored. The rows stay in the manager's database: they are never pushed, never part of an event the apps receive,
// and no extension reads them; built-in modules read them through modapi.OwnerUtterancePort. They are kept as long as
// session_work_events (workKeep) and pruned with them.

const (
	// ownerUtteranceTextMax is the most of one line kept, in characters (the table's check, utterance.Words).
	ownerUtteranceTextMax = 8000
	// ownerUtteranceTitleMax and ownerUtteranceDirMax are the most of a title and of a directory kept.
	ownerUtteranceTitleMax = 200
	ownerUtteranceDirMax   = 1000
	// ownerUtterancePrincipal is who the hub authenticated for an app send that carries OwnerInputApp (hub personSent).
	ownerUtterancePrincipal = "full_device"
	// ownerUtteranceAtItem names an app send without a client message id by its time: "at:<RFC 3339, nanoseconds>".
	ownerUtteranceAtItem = "at:"
)

// ownerUtteranceStore is owner_utterances (db/owner_utterances.go): only the manager reads and writes it.
type ownerUtteranceStore interface {
	PutOwnerUtterance(ctx context.Context, r db.OwnerUtteranceRow) (bool, error)
	OwnerUtterances(ctx context.Context, q db.OwnerUtteranceQuery) ([]db.OwnerUtteranceRow, error)
	SortOwnerUtterance(ctx context.Context, t db.OwnerUtteranceTriage) error
	PruneOwnerUtterances(ctx context.Context, before time.Time) error
}

var _ ownerUtteranceStore = (*db.DB)(nil)

// utteranceDB is the queue's store, nil without a database.
func (s *Service) utteranceDB() ownerUtteranceStore {
	st, _ := s.store().(ownerUtteranceStore)
	return st
}

// ownerWordsLine is the owner's words in a user line the chat search index kept (its body, chatsearch.IndexText), as
// the weekly review reads them (OwnerWords) and the queue keeps them: false for a command and for a message Persona
// injected that the index's own reading let through.
func ownerWordsLine(body string) (string, bool) {
	text := strings.TrimSpace(body)
	if text == "" || strings.HasPrefix(text, "/") || prompts.ParseInjected(text) != nil {
		return "", false
	}
	return text, true
}

// ownerUtteranceText is raw as the queue keeps it: what looks like a secret or a token masked (the sharing scrubber,
// best effort), clipped to ownerUtteranceTextMax characters. A text with nothing to mask is kept as written (the
// scrubber's normalization undone); false when it cannot be read (not UTF-8, or over the scrubber's 1 MiB).
func ownerUtteranceText(raw string) (string, bool) {
	masked, err := transcript.SanitizeShareText(raw)
	if err != nil {
		return "", false
	}
	if masked == norm.NFKC.String(strings.ReplaceAll(raw, "\r\n", "\n")) {
		masked = raw // nothing masked: the owner's words exactly as they wrote them
	}
	masked = strings.TrimSpace(textfmt.Clip(strings.TrimSpace(masked), ownerUtteranceTextMax-1))
	return masked, masked != ""
}

// errUtteranceUnreadable: a line's text cannot be masked (not UTF-8, or over the scrubber's limit), so it is not kept.
var errUtteranceUnreadable = errors.New("owner words: text cannot be masked")

// ownerUtteranceArrival is the line r, with the evidence its rule saw, as owner_utterances stores it: its text masked
// and clipped, its titles and directory cut, and checked by the core (utteranceadapt.Arrival). The writers at
// arrival and the backfill both go through it.
func ownerUtteranceArrival(r utteranceadapt.Record, evidence modapi.OwnerUtteranceEvidence) (db.OwnerUtteranceRow, error) {
	text, ok := ownerUtteranceText(r.Text)
	if !ok {
		return db.OwnerUtteranceRow{}, errUtteranceUnreadable
	}
	r.Text = text
	r.TabTitle = textfmt.Cut(strings.TrimSpace(r.TabTitle), ownerUtteranceTitleMax)
	r.Directory = textfmt.Cut(r.Directory, ownerUtteranceDirMax)
	r.ConversationTitle = textfmt.Cut(strings.TrimSpace(r.ConversationTitle), ownerUtteranceTitleMax)
	row, err := utteranceadapt.Arrival(r, evidence)
	if err != nil {
		return db.OwnerUtteranceRow{}, err
	}
	return ownerUtteranceRow(row), nil
}

// keepOwnerUtterance stores one line, once (its place keeps it), in a counted background write; a line the core
// refuses or that cannot be masked is left out, and logged by its computer only.
func (s *Service) keepOwnerUtterance(r utteranceadapt.Record, evidence modapi.OwnerUtteranceEvidence) {
	st := s.utteranceDB()
	if st == nil {
		return
	}
	row, err := ownerUtteranceArrival(r, evidence)
	if err != nil {
		s.logf("assistant: owner words on %s: %v", r.Machine, err)
		return
	}
	s.startEventWrite(func() {
		ctx, cancel := context.WithTimeout(context.Background(), db.BackgroundWriteTimeout)
		defer cancel()
		if _, err := st.PutOwnerUtterance(ctx, row); err != nil {
			s.logf("assistant: owner words on %s: store: %v", row.MachineID, err)
		}
	})
}

// noteOwnerConversationLines keeps the owner's lines among a page the chat search index just stored for the
// conversation c, named as the weekly review names it: rows are what the index kept of the page (searchRows,
// chatsearch.IndexText), items the page itself, for the client message id a line carries. Lines older than the retention, and lines without a time, are left out:
// the index reads a new conversation's whole history.
func (s *Service) noteOwnerConversationLines(ctx context.Context, c proto.Session, rows []db.SearchItemRow, items []proto.Item, now time.Time) {
	if s.utteranceDB() == nil {
		return
	}
	title := ""
	var sent map[string]string // item id → client message id
	for _, r := range rows {
		if r.Role != "user" || r.TS.IsZero() || r.TS.Before(now.Add(-workKeep)) {
			continue
		}
		text, ok := ownerWordsLine(r.Body)
		if !ok {
			continue
		}
		if sent == nil {
			title = conversationName(c, s.settings(ctx).Main)
			sent = make(map[string]string, len(items))
			for _, it := range items {
				if it.ClientMsgID != "" {
					sent[it.ID] = it.ClientMsgID
				}
			}
		}
		s.keepOwnerUtterance(utteranceadapt.Record{
			At: r.TS, Channel: string(modapi.OwnerUtteranceChannelPersona), Source: string(modapi.OwnerUtteranceSourceOwnerApp),
			Machine: c.MachineID, Session: c.SessionID, Item: r.ItemID, ConversationTitle: title, Text: text,
		}, modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleChatSearch, ClientMsgID: wireids.ClientMsgID(sent[r.ItemID])})
	}
}

// noteOwnerAgentUtterance keeps a message the owner's app sent the Agent ref, as noteOwnerAgentInput recorded it: the
// client message id names it (the transcript line it becomes does not exist yet), else the hub's time. A session of
// the health space is left out; the Agent's tab, directory and title are read off its node's list when it is there.
func (s *Service) noteOwnerAgentUtterance(ref SessionRef, text, clientMsgID string, at time.Time) {
	if s.utteranceDB() == nil {
		return
	}
	r := utteranceadapt.Record{
		At: at, Channel: string(modapi.OwnerUtteranceChannelPersona), Source: string(modapi.OwnerUtteranceSourceOwnerApp),
		Machine: ref.MachineID, Session: ref.SessionID, Item: ownerAgentInputItem(clientMsgID, at), Text: text,
	}
	if c, ok := s.nodeSession(ref.MachineID, ref.SessionID); ok {
		if runSpace(c) == SpaceHealth {
			return
		}
		r.TabTitle, r.Directory, r.ConversationTitle = c.RenamableTabName(), c.Cwd, ownTitle(c)
	}
	s.keepOwnerUtterance(r, modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleOwnerInput,
		Route: assistantwire.OwnerInputApp, Principal: ownerUtterancePrincipal, ClientMsgID: wireids.ClientMsgID(clientMsgID)})
}

// ownerAgentInputItem names an app send in its Agent's session: its client message id, else the hub's time.
func ownerAgentInputItem(clientMsgID string, at time.Time) string {
	if clientMsgID != "" {
		return clientMsgID
	}
	return ownerUtteranceAtItem + at.UTC().Format(time.RFC3339Nano)
}

// pruneOwnerUtterances deletes the lines older than the retention, with session_work_events.
func (s *Service) pruneOwnerUtterances(ctx context.Context, now time.Time) {
	if st := s.utteranceDB(); st != nil {
		if err := st.PruneOwnerUtterances(ctx, now.Add(-workKeep)); err != nil {
			s.logf("assistant: owner words: prune: %v", err)
		}
	}
}

// ownerUtteranceRow is r as owner_utterances stores it.
func ownerUtteranceRow(r utteranceadapt.Record) db.OwnerUtteranceRow {
	return db.OwnerUtteranceRow{
		ID: r.ID, At: r.At, Channel: r.Channel, MachineID: r.Machine, SessionID: r.Session, ItemID: r.Item,
		TabTitle: r.TabTitle, Directory: r.Directory, ConversationTitle: r.ConversationTitle, Text: r.Text,
		Source: r.Source, Evidence: r.Evidence, TriageState: r.State, Triage: r.Triage, TriageReason: r.Reason,
		TriageModel: r.Model, TriagePromptVersion: r.PromptVersion, TriagedAt: r.TriagedAt, Corrected: r.Corrected,
		CorrectedAt: r.CorrectedAt,
	}
}

// ownerUtteranceRecord is a stored row as the adapter reads it.
func ownerUtteranceRecord(r db.OwnerUtteranceRow) utteranceadapt.Record {
	return utteranceadapt.Record{
		ID: r.ID, At: r.At, Channel: r.Channel, Machine: r.MachineID, Session: r.SessionID, Item: r.ItemID,
		TabTitle: r.TabTitle, Directory: r.Directory, ConversationTitle: r.ConversationTitle, Text: r.Text,
		Source: r.Source, Evidence: r.Evidence, State: r.TriageState, Triage: r.Triage, Reason: r.TriageReason,
		Model: r.TriageModel, PromptVersion: r.TriagePromptVersion, TriagedAt: r.TriagedAt, Corrected: r.Corrected,
		CorrectedAt: r.CorrectedAt,
	}
}

// ---- modapi.OwnerUtterancePort ----

// ownerUtterancePort serves the queue to built-in modules.
type ownerUtterancePort struct{ s *Service }

var _ modapi.OwnerUtterancePort = ownerUtterancePort{}

// errNoUtteranceStore: this manager has no database, so no queue.
var errNoUtteranceStore = errors.New("no database on this hub")

// OwnerUtterances reads one page, asking for one line more to tell whether another page follows.
func (p ownerUtterancePort) OwnerUtterances(ctx context.Context, q modapi.OwnerUtteranceQuery) (modapi.OwnerUtterancePage, error) {
	st := p.s.utteranceDB()
	if st == nil {
		return modapi.OwnerUtterancePage{}, errNoUtteranceStore
	}
	q, err := utteranceadapt.Query(q)
	if err != nil {
		return modapi.OwnerUtterancePage{}, err
	}
	read := db.OwnerUtteranceQuery{Since: q.Since, Until: q.Until, Limit: q.Limit + 1}
	for _, x := range q.Sources {
		read.Sources = append(read.Sources, string(x))
	}
	for _, x := range q.States {
		read.States = append(read.States, string(x))
	}
	if q.After != "" {
		at, id, ok := parseUtteranceCursor(q.After)
		if !ok {
			return modapi.OwnerUtterancePage{}, errors.Join(modapi.ErrOwnerUtteranceInvalid, errors.New("not a cursor"))
		}
		read.AfterAt, read.AfterID = at, id
	}
	rows, err := st.OwnerUtterances(ctx, read)
	if err != nil {
		return modapi.OwnerUtterancePage{}, err
	}
	page := modapi.OwnerUtterancePage{Utterances: make([]modapi.OwnerUtterance, 0, min(len(rows), q.Limit))}
	for i, r := range rows {
		if i == q.Limit {
			last := rows[i-1]
			page.Next = utteranceCursor(last.At, last.ID)
			break
		}
		page.Utterances = append(page.Utterances, utteranceadapt.Utterance(ownerUtteranceRecord(r)))
	}
	return page, nil
}

// SortOwnerUtterance records a triage's result, at the manager's time.
func (p ownerUtterancePort) SortOwnerUtterance(ctx context.Context, sort modapi.OwnerUtteranceSort) error {
	st := p.s.utteranceDB()
	if st == nil {
		return errNoUtteranceStore
	}
	r, err := utteranceadapt.Triage(sort)
	if err != nil {
		return err
	}
	err = st.SortOwnerUtterance(ctx, db.OwnerUtteranceTriage{ID: r.ID, State: r.State, Triage: r.Triage, Reason: r.Reason,
		Model: r.Model, PromptVersion: r.PromptVersion, At: time.Now().UTC()})
	switch {
	case errors.Is(err, db.ErrUtteranceMissing):
		return modapi.ErrOwnerUtteranceMissing
	case errors.Is(err, db.ErrUtteranceCorrected):
		return modapi.ErrOwnerUtteranceCorrected
	}
	return err
}

// utteranceCursor names the line (at, id) a page ended on: "<unix nanoseconds>.<id>"; parseUtteranceCursor reads it.
func utteranceCursor(at time.Time, id int64) modapi.OwnerUtteranceCursor {
	return modapi.OwnerUtteranceCursor(strconv.FormatInt(at.UnixNano(), 10) + "." + strconv.FormatInt(id, 10))
}

func parseUtteranceCursor(c modapi.OwnerUtteranceCursor) (time.Time, int64, bool) {
	at, id, found := strings.Cut(string(c), ".")
	ns, err := strconv.ParseInt(at, 10, 64)
	n, err2 := strconv.ParseInt(id, 10, 64)
	if !found || err != nil || err2 != nil || n <= 0 {
		return time.Time{}, 0, false
	}
	return time.Unix(0, ns).UTC(), n, true
}
