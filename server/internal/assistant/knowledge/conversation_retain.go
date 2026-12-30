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
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type conversationReader interface {
	MemoryBinding(context.Context, string, string) (string, time.Time, bool)
	MemoryReadable(context.Context, string, string) bool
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
		pending := c.activeConversations(ctx, e, writer.ConversationSources(consumer), "retain", func(session, project string) bool {
			_, _, valid := reader.MemoryBinding(ctx, session, project)
			return valid
		})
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
					c.host.Logf("kb: conversation memory pending, will retry")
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
	for _, line := range lines {
		if _, seen := byID[line.id]; seen || cp.Done[line.id] {
			continue
		}
		byID[line.id] = line
		if len(cp.Pending) != 0 {
			continue
		}
		if line.user && line.card == "" {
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
	machine, since, ok := reader.MemoryBinding(ctx, session, project)
	if !ok || !e.Store.ConversationProjectAllowed(project) || project != "" && e.ArchiveHidden(kb.KindProject, project) {
		return nil
	}
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return memorypurge.ErrUnavailable
	}
	source := ext.ExperimentalConversationSource(project, session)
	key := "kb.retain.dialog." + string(consumer) + "." + source
	var cp conversationCheckpoint
	if _, err := st.Setting(ctx, key, &cp); err != nil {
		return err
	}
	if !cp.Since.Equal(since) {
		cp.Since, cp.Cursor, cp.Next = since, kbwire.ConversationCursor{}, kbwire.ConversationCursor{}
	}
	persist := func() error {
		return memorypurge.CommitWork(ctx, func() error {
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
	}
	save := func() error {
		again()
		return persist()
	}
	// Keep the source out of this round. Its cursor stays before the failed text.
	backoff := func() error {
		cp.RetryAt = time.Now().Add(conversationRetryDelays[min(cp.Failures, len(conversationRetryDelays)-1)])
		cp.Failures++
		return persist()
	}
	complete := func() error {
		if cp.Done == nil {
			cp.Done = make(map[string]bool)
		}
		for _, id := range cp.Pending {
			cp.Done[id] = true
		}
		for _, card := range cp.Cards {
			cp.Done[card] = true
		}
		cp.Cards = nil
		cp.Cursor = cp.Next
		cp.Pending, cp.Ticket = nil, nil
		cp.Failures, cp.RetryAt = 0, time.Time{}
		return save()
	}
	if cp.Ticket != nil {
		status, err := writer.PollMemoryRetain(ctx, consumer, *cp.Ticket)
		if err != nil {
			return err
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
	// A reset or a partially delivered oversized message may put completed
	// lines in this window. Only unseen text counts toward the page budget.
	size := 0
	seen := make(map[string]bool)
	w, err := reader.MemoryWindow(ctx, machine, session, project, since, cp.Cursor, func(page []kbwire.ConversationLine) bool {
		progress()
		for _, l := range conversationLines(kbwire.ConversationWindow{Lines: page}) {
			if !cp.Done[l.id] && !seen[l.id] {
				size += utf8.RuneCountInString(l.text) + 1
				seen[l.id] = true
			}
		}
		return size > conversationTarget
	})
	if err != nil {
		return err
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
		batch := batchIdentity(cp.Pending)
		raw, _ := json.Marshal([]string{string(consumer), source, batch, batch})
		op := fmt.Sprintf("retain-%x", sha256.Sum256(raw))
		status, err := writer.PollMemoryRetain(ctx, consumer, kbwire.RetainSubmitted{Project: project, Operation: op, Reconcile: true})
		if err != nil {
			return err
		}
		cp.Next = cp.Cursor
		switch status {
		case "complete":
			return complete()
		case "absent":
			cp.Pending, cp.Cards = nil, nil
			return save()
		case "failed", "cancelled":
			cp.Pending, cp.Cards = nil, nil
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
		if next := nextCursor(w, lines, cp, nil); next != cp.Cursor {
			cp.Cursor = next
			return save()
		}
		return nil
	}
	if len(cp.Pending) == 0 {
		cp.Pending = ids
		for _, line := range lines {
			if line.card != "" && slices.Contains(ids, line.id) {
				cp.Cards = append(cp.Cards, line.card)
			}
		}
		cp.Next = nextCursor(w, lines, cp, ids)
		if err := save(); err != nil {
			return err
		}
	}
	batch := batchIdentity(ids)
	ref := kbwire.DurableSourceRef{
		Kind: "conversation", SourceID: kbwire.SourceID(source), SourceEpoch: "conversation", Day: batch,
		ChatID: kbwire.ArchiveChatID(source), ObservedAt: stamp.UTC(), Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(body))),
	}
	event := kbwire.DurableEvent{
		StreamID: kbwire.EventStreamID(source), EventID: kbwire.SourceEventID(batch), Position: 1,
		Kind: kbwire.SourceUpdated, SourceRefs: []kbwire.DurableSourceRef{ref}, ObservedAt: ref.ObservedAt,
	}
	material := kbwire.RetainMaterial{Project: project, Ref: ref, Content: body, Categories: []string{}, Context: "Conversation in chronological order. Preserve the final choice and its time. Earlier conflicting choices are historical."}
	err = c.memoryRetainer.RetainMemorySource(ctx, consumer, event, material, func() (func(), error) {
		m, at, valid := reader.MemoryBinding(ctx, session, project)
		if !valid || m != machine || !at.Equal(since) || !sameConversation(writer.ConversationSources(consumer), session, project) || project != "" && e.ArchiveHidden(kb.KindProject, project) {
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
		return err
	}
	return complete()
}

// The extension checks every parent of a synthesized observation. Only
// digests of currently authorized documents cross the process boundary.
func (c *Component) conversationEvidence(ctx context.Context, selected map[string]string) (map[string][]string, func(string) bool) {
	opened, settings := c.kb.cur.Load(), c.Settings(ctx)
	reader, ok := c.host.(conversationReader)
	if opened == nil || !ok || settings == nil || settings.Off || !sameKBSettings(opened.set, *settings) {
		return nil, nil
	}
	e := opened.eng
	out := make(map[string][]string)
	active := c.activeConversations(ctx, e, selected, "recall", func(session, project string) bool {
		return reader.MemoryReadable(ctx, session, project)
	})
	if ctx.Err() != nil {
		return nil, nil
	}
	for session, project := range active {
		if project != "" && out["project:"+project] == nil {
			out["project:"+project] = e.Store.CurrentProjectDigests(project)
		}
		out[ext.ExperimentalConversationSource(project, session)] = []string{project}
	}
	for _, project := range selected {
		if _, ok := out["project:"+project]; project != "" && !ok {
			out["project:"+project] = []string{ext.ExperimentalConversationInactive}
		}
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

// activeConversations keeps the selections whose conversation can stand in for
// the project's summaries now. The rest keep their ordinary sources. Only a
// change of state is logged, by session and path, because reads are frequent.
func (c *Component) activeConversations(ctx context.Context, e *kb.Engine, selected map[string]string, path string, bound func(session, project string) bool) map[string]string {
	active := make(map[string]string, len(selected))
	for session, project := range selected {
		ok := (project == "" || e.Store.ConversationProjectAllowed(project) && !e.ArchiveHidden(kb.KindProject, project)) && bound(session, project)
		if ctx.Err() != nil {
			return active // a cancelled check says nothing about the binding
		}
		if ok {
			active[session] = project
		}
		was, seen := c.conversationActive.Swap([3]string{path, session, project}, ok)
		if !ok && (!seen || was.(bool)) {
			c.host.Logf("kb: conversation memory %s inactive session=%s: no eligible binding, using ordinary sources", path, session)
		} else if ok && seen && !was.(bool) {
			c.host.Logf("kb: conversation memory %s active again session=%s", path, session)
		}
	}
	return active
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
	return ok && trialSummary(e, c.activeConversations(ctx, e, selected, "retain", func(session, project string) bool {
		_, _, valid := reader.MemoryBinding(ctx, session, project)
		return valid
	}), ref)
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
