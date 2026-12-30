package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type conversationReader interface {
	// Both say why a conversation is not eligible with a kbwire.ConversationFailure.
	MemoryBinding(context.Context, string, string) (string, time.Time, error)
	// MemoryReadable answers for every selected conversation from one read.
	MemoryReadable(context.Context, map[string]string) map[string]error
	MemoryWindow(context.Context, string, string, string, time.Time, kbwire.ConversationCursor, func([]kbwire.ConversationLine) bool) (kbwire.ConversationWindow, error)
}

type conversationWriter interface {
	ConversationSources(kbwire.EventConsumer) map[string]string
	receiptPoller
}

type conversationCheckpoint struct {
	Since   time.Time
	Cards   []string
	Cursor  kbwire.ConversationCursor
	Next    kbwire.ConversationCursor
	Version int64
	Done    map[string]bool
	Pending []string
	Ticket  *kbwire.RetainSubmitted
	// A failed extraction may already have been billed, so the wait before
	// the next attempt must survive a restart.
	Failures int
	RetryAt  time.Time
	// Unsettled is when the oldest work still without a result began: a read
	// that fails, or a batch without a confirmed receipt.
	Unsettled time.Time
	// Projection is the version of the rules that chose the delivered lines.
	Projection int
	// Batches are the delivered documents. Rebuild lists those an older
	// projection wrote, oldest first, until each has been replaced in place.
	Batches []conversationDocument
	Rebuild []conversationDocument
	// Replaces is the document the staged batch overwrites, if any.
	Replaces string
}

// A document keeps its identity when its text is rebuilt. Last is its final line.
type conversationDocument struct{ ID, Last string }

// Raise conversationProjection when the same history yields other lines.
// Version 2 keeps the turn across tool results and reads queued owner input.
const conversationProjection = 2

// A conversation replaces the project's summaries only while it delivers.
type conversationHealth struct {
	ready     bool
	unsettled time.Time
	purges    uint64 // memorypurge.Revision when it was read
}

func (h conversationHealth) replacesSummaries(now time.Time) bool {
	return h.ready && h.purges == memorypurge.Revision() && (h.unsettled.IsZero() || now.Sub(h.unsettled) < chatRetainWindow)
}

func conversationKey(consumer kbwire.EventConsumer, project, session string) string {
	return "kb.retain.dialog." + string(consumer) + "." + ext.ExperimentalConversationSource(project, session)
}

// conversationDelivers is the lane's last state. Only the lane writes the
// checkpoint, so its copy in memory is current. After a restart the lane reads
// it before anything else. Until then, and after a purge, or when it cannot be
// read, the summaries stay. cached never waits for the store.
func (c *Component) conversationDelivers(ctx context.Context, key string, cached bool) bool {
	if h, ok := c.conversationHealth.Load(key); ok && h.(conversationHealth).purges == memorypurge.Revision() {
		return h.(conversationHealth).replacesSummaries(time.Now())
	} else if cached {
		return false
	}
	purges := memorypurge.Revision()
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return false
	}
	var cp conversationCheckpoint
	if _, err := st.Setting(ctx, key, &cp); err != nil {
		return false
	}
	h := conversationHealth{len(cp.Done) > 0, cp.Unsettled, purges}
	c.conversationHealth.Store(key, h)
	return h.replacesSummaries(time.Now())
}

// conversationFailed starts the clock of a conversation that cannot be read or
// sent. The cursor and the staged batch stay as they are.
func (c *Component) conversationFailed(ctx context.Context, key string) {
	now := time.Now().UTC()
	if h, ok := c.conversationHealth.Load(key); ok {
		if h := h.(conversationHealth); h.unsettled.IsZero() {
			h.unsettled = now
			c.conversationHealth.Store(key, h)
		}
	}
	st := memorypurge.StoreOf(c.host.Store())
	work, err := memorypurge.CaptureWork(ctx, c.host.Store())
	if st == nil || err != nil {
		return
	}
	_ = memorypurge.CommitWork(work, func() error {
		_, err := st.UpdateSetting(work, key, func(raw json.RawMessage) (json.RawMessage, error) {
			var cp conversationCheckpoint
			if len(raw) > 0 && json.Unmarshal(raw, &cp) != nil {
				return nil, errRetainChanged
			}
			if cp.Unsettled.IsZero() {
				cp.Unsettled = now
			}
			return json.Marshal(cp)
		})
		return err
	})
}

var conversationRetryDelays = []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour}

type conversationLine struct {
	id     string
	at     time.Time
	text   string
	user   bool
	card   string
	cursor kbwire.ConversationCursor
}

func (c *Component) conversationLane() *Lane {
	var due time.Time
	return &Lane{name: "conversation-retain", run: func(ctx context.Context, e *kb.Engine) {
		reader, ok := c.host.(conversationReader)
		writer, enabled := c.memoryRetainer.(conversationWriter)
		if !ok || !enabled || e.Store.ReadOnly() || time.Now().Before(due) {
			return
		}
		due = time.Now().Add(time.Minute)
		consumer := c.memoryRetainer.MemoryRetainConsumer()
		if consumer == "" {
			return
		}
		if opt := c.rawOptions(consumer); opt.Enabled {
			if auto, ok := reader.(originalReader); ok {
				due = time.Now().Add(15 * time.Second)
				c.originalRound(ctx, e, auto, writer, consumer, opt)
			}
			return
		}
		pending := c.boundConversations(ctx, e, writer.ConversationSources(consumer), "retain", retainBinding(ctx, reader))
		c.deliveringConversations(ctx, consumer, pending, false) // recall uses what this reads
		// Give each source a turn, then drain the backlog in this lane only.
		until := time.Now().Add(90 * time.Second)
		for len(pending) > 0 && time.Now().Before(until) {
			next := make(map[string]string)
			for session, project := range pending {
				if ctx.Err() != nil || !sameConversation(writer.ConversationSources(consumer), session, project) {
					continue
				}
				// Limit stalls, not the total duration of a sparse transcript.
				round, cancel := context.WithCancel(ctx)
				stall := time.AfterFunc(memoryRetainRoundTimeout, cancel)
				work, err := memorypurge.CaptureWork(round, c.host.Store())
				if err == nil {
					err = c.stepConversation(work, e, reader, writer, consumer, session, project, func() { next[session] = project }, func() { stall.Reset(memoryRetainRoundTimeout) })
				}
				stall.Stop()
				cancel()
				if err != nil && ctx.Err() == nil {
					delete(next, session)
					if !c.rawOptions(consumer).Enabled {
						c.conversationFailed(ctx, conversationKey(consumer, project, session))
					}
					c.host.Logf("kb: conversation memory failed session=%s %v, will retry", session, kbwire.ConversationStep("unknown", err))
				}
			}
			pending = next
			if len(pending) > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
				}
			}
		}
	}}
}

const conversationTarget = 12000

// Stable identities survive changes in the logical sequence. Split an
// oversized message before checkpointing so its remaining text stays eligible.
func conversationLines(w kbwire.ConversationWindow) []conversationLine {
	var lines []conversationLine
	for _, line := range w.Lines {
		prefix := line.At.UTC().Format(time.RFC3339Nano) + " "
		text := []rune(line.Text)
		for part := 0; len(text) > 0; part++ {
			n := min(len(text), conversationTarget-len(prefix)-1)
			body := prefix + string(text[:n])
			hash := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", line.ID, part, body))))
			l := conversationLine{id: hash, at: line.At, text: body, user: line.User && part == 0}
			if line.Card {
				// A title edit does not create a new answer. Keep the content
				// hash for pending replay and the receipt identity for completion.
				l.card = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", line.ID, part))))
			}
			text = text[n:]
			if len(text) == 0 {
				l.cursor = line.Cursor
			} else if part == 0 {
				if line.User {
					prefix += "User: "
				} else {
					prefix += "Assistant: "
				}
			}
			lines = append(lines, l)
		}
	}
	slices.SortStableFunc(lines, func(a, b conversationLine) int { return a.at.Compare(b.at) })
	return lines
}

func conversationBatch(lines []conversationLine, cp conversationCheckpoint, quiet bool) ([]string, string, time.Time, error) {
	byID := make(map[string]conversationLine)
	ids := cp.Pending
	size, boundary := 0, 0
	ready := len(ids) != 0
	ended := false // the document being rebuilt has all of its old lines
	for _, line := range lines {
		if _, seen := byID[line.id]; seen || cp.Done[line.id] {
			continue
		}
		byID[line.id] = line
		if len(cp.Pending) != 0 {
			continue
		}
		if line.user && line.card == "" {
			if ended {
				ready = true
				break
			}
			boundary = len(ids)
		}
		size += utf8.RuneCountInString(line.text) + 1
		if size > conversationTarget && len(ids) > 0 {
			if boundary > 0 {
				ids = ids[:boundary]
			}
			ready = true
			break
		}
		ids = append(ids, line.id)
		if len(cp.Rebuild) > 0 && line.id == cp.Rebuild[0].Last {
			// The last one also takes the rest of its turn. An earlier one
			// must leave the next document's lines alone.
			if ended = len(cp.Rebuild) == 1; !ended {
				ready = true
				break
			}
		}
	}
	if !ready && !quiet {
		return nil, "", time.Time{}, nil
	}
	var body strings.Builder
	var stamp time.Time
	for _, id := range ids {
		line, ok := byID[id]
		if !ok {
			return nil, "", time.Time{}, errRetainChanged
		}
		body.WriteString(line.text)
		body.WriteByte('\n')
		stamp = line.at
	}
	return ids, body.String(), stamp, nil
}

// submission is the document and operation of a batch. Overwriting a document
// needs an operation of its own and a higher revision.
func (cp conversationCheckpoint) submission(ids []string) (document, operation string, revision kbwire.EventPosition) {
	batch := batchIdentity(ids)
	if cp.Replaces == "" {
		return batch, batch, 1
	}
	return cp.Replaces, batchIdentity(append([]string{fmt.Sprint("projection-", conversationProjection)}, ids...)), conversationProjection
}

func conversationOperation(consumer kbwire.EventConsumer, source, document, operation string) string {
	raw, _ := json.Marshal([]string{string(consumer), source, operation, document})
	return fmt.Sprintf("retain-%x", sha256.Sum256(raw))
}

// deliveredDocuments finds the documents an earlier projection wrote. Its
// checkpoint kept only line fingerprints, so group them again and accept the
// grouping only when the engine confirms every resulting operation.
func (c *Component) deliveredDocuments(ctx context.Context, writer conversationWriter, consumer kbwire.EventConsumer, source, project string, done map[string]bool, read func(kbwire.ConversationCursor) (kbwire.ConversationWindow, error)) ([]conversationDocument, error) {
	var lines []conversationLine
	seen := map[string]bool{}
	for cursor, more := (kbwire.ConversationCursor{}), true; more; {
		w, err := read(cursor)
		if err != nil {
			return nil, kbwire.ConversationStep("read", err)
		}
		for _, line := range conversationLines(w) {
			if done[line.id] && !seen[line.id] {
				seen[line.id] = true
				lines = append(lines, line)
			}
		}
		if more = w.More; more && w.End == cursor {
			return nil, kbwire.ConversationRefused("previous_documents", "history_stalled")
		}
		cursor = w.End
	}
	slices.SortStableFunc(lines, func(a, b conversationLine) int { return a.at.Compare(b.at) })
	var out []conversationDocument
	for sent := (conversationCheckpoint{Done: map[string]bool{}}); ; {
		ids, _, _, err := conversationBatch(lines, sent, true)
		if err != nil || len(ids) == 0 {
			break
		}
		doc := conversationDocument{batchIdentity(ids), ids[len(ids)-1]}
		status, err := writer.PollMemoryRetain(ctx, consumer, kbwire.RetainSubmitted{Project: project, Operation: conversationOperation(consumer, source, doc.ID, doc.ID), Reconcile: true})
		if err != nil {
			return nil, kbwire.ConversationStep("previous_documents", err)
		}
		if status != "complete" {
			return nil, kbwire.ConversationRefused("previous_documents", "not_found")
		}
		out = append(out, doc)
		for _, id := range ids {
			sent.Done[id] = true
		}
	}
	if len(out) == 0 {
		return nil, kbwire.ConversationRefused("previous_documents", "not_found")
	}
	return out, nil
}

func batchIdentity(ids []string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(ids, "."))))
}

// Never checkpoint past an unsent line, even if timestamps were reordered.
func nextCursor(w kbwire.ConversationWindow, lines []conversationLine, cp conversationCheckpoint, ids []string) kbwire.ConversationCursor {
	minUnsent := 0
	for _, line := range lines {
		if !cp.Done[line.id] && !slices.Contains(ids, line.id) {
			if line.cursor.After == 0 {
				return cp.Cursor
			}
			if minUnsent == 0 || line.cursor.After < minUnsent {
				minUnsent = line.cursor.After
			}
		}
	}
	if minUnsent == 0 {
		return w.End
	}
	next := cp.Cursor
	for _, line := range lines {
		if line.cursor.After > next.After && line.cursor.After < minUnsent {
			next = line.cursor
		}
	}
	return next
}

func sameConversation(selected map[string]string, session, project string) bool {
	current, ok := selected[session]
	return ok && current == project
}

func (c *Component) stepConversation(ctx context.Context, e *kb.Engine, reader conversationReader, writer conversationWriter, consumer kbwire.EventConsumer, session, project string, again, progress func()) error {
	machine, since, err := reader.MemoryBinding(ctx, session, project)
	if err != nil || !e.Store.ConversationProjectAllowed(project) || project != "" && e.ArchiveHidden(kb.KindProject, project) {
		return nil
	}
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return memorypurge.ErrUnavailable
	}
	source := ext.ExperimentalConversationSource(project, session)
	key, purges := conversationKey(consumer, project, session), memorypurge.Revision()
	if c.rawOptions(consumer).Enabled {
		return kbwire.ErrRetainClassificationChanged
	}
	var cp conversationCheckpoint
	if _, err := st.Setting(ctx, key, &cp); err != nil {
		return kbwire.ConversationStep("checkpoint", err)
	}
	note := func() {
		c.conversationHealth.Store(key, conversationHealth{len(cp.Done) > 0, cp.Unsettled, purges})
	}
	note()
	waiting := func() {
		if cp.Unsettled.IsZero() {
			cp.Unsettled = time.Now().UTC()
		}
	}
	if !cp.Since.Equal(since) {
		cp.Since, cp.Cursor, cp.Next = since, kbwire.ConversationCursor{}, kbwire.ConversationCursor{}
	}
	persist := func() error {
		err := memorypurge.CommitWork(ctx, func() error {
			_, err := st.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
				var old conversationCheckpoint
				if len(raw) > 0 && json.Unmarshal(raw, &old) != nil || old.Version != cp.Version {
					return nil, errRetainChanged
				}
				cp.Version++
				return json.Marshal(cp)
			})
			return err
		})
		if err == nil {
			note()
		}
		return kbwire.ConversationStep("checkpoint", err)
	}
	save := func() error {
		again()
		return persist()
	}
	// Keep the source out of this round. Its cursor stays before the failed text.
	backoff := func() error {
		cp.RetryAt = time.Now().Add(conversationRetryDelays[min(cp.Failures, len(conversationRetryDelays)-1)])
		cp.Failures++
		waiting()
		return persist()
	}
	complete := func() error {
		if cp.Done == nil {
			cp.Done = make(map[string]bool)
		}
		if n := len(cp.Pending); n > 0 && cp.Projection == conversationProjection {
			document, _, _ := cp.submission(cp.Pending)
			cp.Batches = append(cp.Batches, conversationDocument{document, cp.Pending[n-1]})
		}
		if len(cp.Rebuild) > 0 {
			if cp.Rebuild[0].ID = ""; slices.Contains(cp.Pending, cp.Rebuild[0].Last) {
				cp.Rebuild = cp.Rebuild[1:]
			}
		}
		cp.Replaces = ""
		for _, id := range cp.Pending {
			cp.Done[id] = true
		}
		for _, card := range cp.Cards {
			cp.Done[card] = true
		}
		cp.Cards = nil
		cp.Cursor = cp.Next
		cp.Pending, cp.Ticket = nil, nil
		cp.Failures, cp.RetryAt, cp.Unsettled = 0, time.Time{}, time.Time{}
		return save()
	}
	if cp.Ticket != nil {
		status, err := writer.PollMemoryRetain(ctx, consumer, *cp.Ticket)
		if err != nil {
			return kbwire.ConversationStep("receipt", err)
		}
		switch status {
		case "complete":
			return complete()
		case "failed", "cancelled":
			cp.Ticket = nil
			return backoff()
		default:
			again()
			return nil
		}
	}
	if time.Now().Before(cp.RetryAt) {
		return nil
	}
	window := func(start kbwire.ConversationCursor, full func([]kbwire.ConversationLine) bool) (kbwire.ConversationWindow, error) {
		return reader.MemoryWindow(ctx, machine, session, project, since, start, func(page []kbwire.ConversationLine) bool {
			progress()
			return full(page)
		})
	}
	if cp.Projection < conversationProjection && len(cp.Pending) == 0 {
		// Deliver the history again under the current rules, over the documents
		// already written. A staged batch settles under its old identity first.
		if len(cp.Done) > 0 {
			docs := cp.Batches
			if len(docs) == 0 {
				if docs, err = c.deliveredDocuments(ctx, writer, consumer, source, project, cp.Done, func(start kbwire.ConversationCursor) (kbwire.ConversationWindow, error) {
					return window(start, func([]kbwire.ConversationLine) bool { return false })
				}); err != nil {
					return err
				}
			}
			cp.Rebuild, cp.Batches, cp.Done = docs, nil, nil
			cp.Cursor, cp.Next = kbwire.ConversationCursor{}, kbwire.ConversationCursor{}
		}
		cp.Projection = conversationProjection
		if err := save(); err != nil {
			return err
		}
	}
	// A reset or a partially delivered oversized message may put completed
	// lines in this window. Only unseen text counts toward the page budget.
	size := 0
	seen := make(map[string]bool)
	w, err := window(cp.Cursor, func(page []kbwire.ConversationLine) bool {
		for _, l := range conversationLines(kbwire.ConversationWindow{Lines: page}) {
			if !cp.Done[l.id] && !seen[l.id] {
				size += utf8.RuneCountInString(l.text) + 1
				seen[l.id] = true
			}
		}
		return size > conversationTarget
	})
	if err != nil {
		return kbwire.ConversationStep("read", err)
	}
	lines := slices.DeleteFunc(conversationLines(w), func(l conversationLine) bool {
		return l.card != "" && cp.Done[l.card]
	})
	// Supervision, tool output and other excluded items also advance w.Last.
	// Only text still waiting to be sent may hold the idle window open.
	var last time.Time
	for _, line := range lines {
		if !cp.Done[line.id] {
			last = line.at
		}
	}
	ids, body, stamp, err := conversationBatch(lines, cp, !w.Working && !w.More && time.Since(last) >= chatRetainWindow)
	if errors.Is(err, errRetainChanged) {
		// The request may have committed before its acknowledgement was lost.
		// Reconcile by the original operation before regrouping surviving lines.
		document, operation, _ := cp.submission(cp.Pending)
		op := conversationOperation(consumer, source, document, operation)
		status, err := writer.PollMemoryRetain(ctx, consumer, kbwire.RetainSubmitted{Project: project, Operation: op, Reconcile: true})
		if err != nil {
			return kbwire.ConversationStep("reconcile", err)
		}
		cp.Next = cp.Cursor
		switch status {
		case "complete":
			return complete()
		case "absent":
			cp.Pending, cp.Cards, cp.Replaces = nil, nil, ""
			return save()
		case "failed", "cancelled":
			cp.Pending, cp.Cards, cp.Replaces = nil, nil, ""
			return backoff()
		default:
			again()
			return nil
		}
	}
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		next := nextCursor(w, lines, cp, nil)
		moved := next != cp.Cursor
		if !moved && cp.Unsettled.IsZero() {
			return nil
		}
		cp.Cursor, cp.Unsettled = next, time.Time{} // the read works again
		if moved {
			return save()
		}
		return persist()
	}
	if len(cp.Pending) == 0 {
		cp.Pending = ids
		if len(cp.Rebuild) > 0 {
			cp.Replaces = cp.Rebuild[0].ID
		}
		for _, line := range lines {
			if line.card != "" && slices.Contains(ids, line.id) {
				cp.Cards = append(cp.Cards, line.card)
			}
		}
		cp.Next = nextCursor(w, lines, cp, ids)
		waiting()
		if err := save(); err != nil {
			return err
		}
	}
	document, operation, revision := cp.submission(ids)
	ref := kbwire.DurableSourceRef{
		Kind: "conversation", SourceID: kbwire.SourceID(source), SourceEpoch: "conversation", Day: document,
		ChatID: kbwire.ArchiveChatID(source), ObservedAt: stamp.UTC(), Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(body))),
	}
	event := kbwire.DurableEvent{
		StreamID: kbwire.EventStreamID(source), EventID: kbwire.SourceEventID(operation), Position: revision,
		Kind: kbwire.SourceUpdated, SourceRefs: []kbwire.DurableSourceRef{ref}, ObservedAt: ref.ObservedAt,
	}
	material := kbwire.RetainMaterial{Project: project, Ref: ref, Content: body, Categories: []string{}, Context: "Conversation in chronological order. Preserve the final choice and its time. Earlier conflicting choices are historical."}
	err = c.memoryRetainer.RetainMemorySource(ctx, consumer, event, material, func() (func(), error) {
		m, at, err := reader.MemoryBinding(ctx, session, project)
		if err != nil || m != machine || !at.Equal(since) || c.rawOptions(consumer).Enabled || !sameConversation(writer.ConversationSources(consumer), session, project) || project != "" && e.ArchiveHidden(kb.KindProject, project) {
			return nil, kbwire.ErrRetainClassificationChanged
		}
		return e.Store.ReserveRetainDispatch(material)
	})
	var ticket *kbwire.RetainSubmitted
	if errors.As(err, &ticket) {
		cp.Ticket = ticket
		return save()
	}
	if err != nil {
		return kbwire.ConversationStep("submit", err)
	}
	return complete()
}

// The check shares the caller's search deadline with the engine.
const slowConversationCheck = 20 * time.Millisecond

// The extension checks every parent of a synthesized observation. Only
// digests of currently authorized documents cross the process boundary.
func (c *Component) conversationEvidence(ctx context.Context, selected map[string]string) (map[string][]string, func(string) bool) {
	opened, settings := c.kb.cur.Load(), c.Settings(ctx)
	reader, ok := c.host.(conversationReader)
	if opened == nil || !ok || settings == nil || settings.Off || !sameKBSettings(opened.set, *settings) {
		return nil, nil
	}
	e, start := opened.eng, time.Now()
	out := make(map[string][]string)
	bound := c.boundConversations(ctx, e, selected, "recall", func(selected map[string]string) map[string]error {
		return reader.MemoryReadable(ctx, selected)
	})
	active := c.deliveringConversations(ctx, c.memoryRetainer.MemoryRetainConsumer(), bound, true)
	if ctx.Err() != nil {
		return nil, nil
	}
	for session, project := range bound {
		out[ext.ExperimentalConversationSource(project, session)] = []string{project}
	}
	for _, project := range active {
		if project != "" && out["project:"+project] == nil {
			out["project:"+project] = projectEvidence(e, project)
		}
	}
	for _, project := range selected {
		if _, ok := out["project:"+project]; project != "" && !ok {
			out["project:"+project] = []string{ext.ExperimentalConversationInactive}
		}
	}
	if took := time.Since(start); took > slowConversationCheck {
		c.host.Logf("kb: conversation memory check of %d conversations took %dms", len(selected), took.Milliseconds())
	}
	var checked sync.Map
	return out, func(ref string) bool {
		if strings.HasPrefix(ref, "conversation:") {
			_, ok := out[ref]
			return ok
		}
		for _, prefix := range []string{"entity:people:", "entity:topics:", "entity:chats:"} {
			if id, ok := strings.CutPrefix(ref, prefix); ok {
				ref = map[string]string{"entity:people:": "person:", "entity:topics:": "topic:", "entity:chats:": "chat:"}[prefix] + id
				break
			}
		}
		if allowed, ok := checked.Load(ref); ok {
			return allowed.(bool)
		}
		allowed := !trialSummary(e, active, kbwire.DurableSourceRef{SourceID: kbwire.SourceID(ref)})
		checked.Store(ref, allowed)
		return allowed
	}
}

// projectEvidence is what recall may use of a project beside its conversation:
// the current text, and the summary's document while a new version of it is
// still being delivered. A project without a shareable summary has no segment.
func projectEvidence(e *kb.Engine, project string) []string {
	digests, summary := e.Store.CurrentProjectEvidence(project)
	if summary.Digest == "" {
		return digests
	}
	stream, _, err := e.Store.SourceEventHead()
	if err != nil || stream == "" {
		return digests
	}
	for _, segment := range memoryhost.SummarySegments(stream, summary, project) {
		digests = append(digests, ext.ExperimentalSummarySegment+segment)
	}
	return digests
}

func retainBinding(ctx context.Context, reader conversationReader) func(map[string]string) map[string]error {
	return func(selected map[string]string) map[string]error {
		out := make(map[string]error, len(selected))
		for session, project := range selected {
			_, _, out[session] = reader.MemoryBinding(ctx, session, project)
		}
		return out
	}
}

// boundConversations keeps the selections that may be sent and recalled now.
// Only a change of state is logged, because reads are frequent.
func (c *Component) boundConversations(ctx context.Context, e *kb.Engine, selected map[string]string, path string, bindings func(map[string]string) map[string]error) map[string]string {
	bound := make(map[string]string, len(selected))
	refused, shareable := bindings(selected), make(map[string]bool)
	for session, project := range selected {
		err, told := refused[session]
		if !told {
			err = kbwire.ConversationRefused("binding", "unknown")
		}
		allowed, read := shareable[project]
		if !read {
			allowed = project == "" || e.Store.ConversationProjectAllowed(project) && !e.ArchiveHidden(kb.KindProject, project)
			shareable[project] = allowed
		}
		if !allowed {
			err = kbwire.ConversationRefused("project", "not_shareable")
		}
		if ctx.Err() != nil {
			return bound // a cancelled check says nothing about the binding
		}
		state := "active"
		if err == nil {
			bound[session] = project
		} else {
			state = "inactive " + kbwire.ConversationStep("binding", err).Error()
		}
		c.conversationState(path, session, project, state)
	}
	return bound
}

// deliveringConversations keeps the bound conversations whose text reaches the
// engine. The other ones do not replace the project's ordinary sources.
func (c *Component) deliveringConversations(ctx context.Context, consumer kbwire.EventConsumer, bound map[string]string, cached bool) map[string]string {
	active := make(map[string]string, len(bound))
	for session, project := range bound {
		ok := c.conversationDelivers(ctx, conversationKey(consumer, project, session), cached)
		if ok {
			active[session] = project
		}
		c.conversationState("summaries", session, project, map[bool]string{true: "replaced", false: "kept until the conversation is delivered"}[ok])
	}
	return active
}

func (c *Component) conversationState(path, session, project, state string) {
	if was, _ := c.conversationActive.Swap([3]string{path, session, project}, state); was != state {
		c.host.Logf("kb: conversation memory %s session=%s %s", path, session, state)
	}
}

func (c *Component) skipTrialSummary(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, ref kbwire.DurableSourceRef) bool {
	writer, ok := c.memoryRetainer.(conversationWriter)
	if !ok {
		return false
	}
	selected := writer.ConversationSources(consumer)
	if !trialSummary(e, selected, ref) {
		return false
	}
	reader, ok := c.host.(conversationReader)
	return ok && trialSummary(e, c.deliveringConversations(ctx, consumer, c.boundConversations(ctx, e, selected, "retain", retainBinding(ctx, reader)), false), ref)
}

func trialSummary(e *kb.Engine, selected map[string]string, ref kbwire.DurableSourceRef) bool {
	if len(selected) == 0 {
		return false
	}
	kind, id, _ := kb.SummarySourceEntity(string(ref.SourceID))
	var projects []string
	switch kind {
	case kb.KindProject:
		if !strings.HasPrefix(string(ref.SourceRevision), "log-") {
			return false
		}
		projects = []string{id}
	case kb.KindPerson:
		person, found, err := e.Store.PersonStrict(id)
		if err != nil || !found {
			return true
		}
		projects = person.Projects
	case kb.KindChat:
		chat, found, err := e.Store.ChatStrict(id)
		if err != nil || !found {
			return true
		}
		projects = chat.Projects
	case kb.KindTopic:
		topic, found := e.Store.Topic(id)
		if !found {
			return true
		}
		projects = topic.Projects
	default:
		return false
	}
	for _, project := range selected {
		if project == "" && len(projects) == 0 || project != "" && slices.Contains(projects, project) {
			return true
		}
	}
	return false
}
