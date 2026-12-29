package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type conversationReader interface {
	MemoryBinding(context.Context, string, string) (string, time.Time, bool)
	MemoryLines(context.Context, string, string, time.Time, func(string, time.Time, string)) error
}

type conversationWriter interface {
	ConversationSources(kbwire.EventConsumer) map[string]string
	receiptPoller
}

type conversationCheckpoint struct {
	Version int64
	Done    map[string]bool
	Pending []string
	Ticket  *kbwire.RetainSubmitted
}

type conversationLine struct {
	id   string
	at   time.Time
	text string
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
		for session, project := range writer.ConversationSources(consumer) {
			if ctx.Err() != nil {
				return
			}
			round, cancel := context.WithTimeout(ctx, memoryRetainRoundTimeout)
			work, err := memorypurge.CaptureWork(round, c.host.Store())
			if err == nil {
				err = c.retainConversation(work, e, reader, writer, consumer, session, project)
			}
			cancel()
			if err != nil && ctx.Err() == nil {
				c.host.Logf("kb: conversation memory pending, will retry")
			}
		}
	}}
}

// Persist only identities. Late arrivals stay eligible even if their sequence
// number predates the last successful batch or a new segment renumbers items.
func conversationBatch(lines []conversationLine, cp conversationCheckpoint, now time.Time) ([]string, string, time.Time, error) {
	slices.SortStableFunc(lines, func(a, b conversationLine) int { return a.at.Compare(b.at) })
	byID := make(map[string]conversationLine)
	ids := cp.Pending
	for _, line := range lines {
		if _, seen := byID[line.id]; seen || cp.Done[line.id] {
			continue
		}
		byID[line.id] = line
		if len(cp.Pending) == 0 && len(ids) < 10 {
			ids = append(ids, line.id)
		}
	}
	if len(ids) == 0 {
		return nil, "", time.Time{}, nil
	}
	var body strings.Builder
	var stamp time.Time
	for i, id := range ids {
		line, ok := byID[id]
		if !ok {
			return nil, "", time.Time{}, errRetainChanged
		}
		if body.Len()+len(line.text)+1 > kbwire.RetainContentMost {
			if i == 0 || len(cp.Pending) > 0 {
				return nil, "", time.Time{}, errRetainChanged
			}
			ids = ids[:i]
			break
		}
		body.WriteString(line.text)
		body.WriteByte('\n')
		stamp = line.at
	}
	if len(cp.Pending) == 0 && len(ids) < 10 && len(byID) == len(ids) && now.Sub(stamp) < 2*time.Minute {
		return nil, "", time.Time{}, nil
	}
	return ids, body.String(), stamp, nil
}

func sameConversation(selected map[string]string, session, project string) bool {
	current, ok := selected[session]
	return ok && current == project
}

func (c *Component) retainConversation(ctx context.Context, e *kb.Engine, reader conversationReader, writer conversationWriter, consumer kbwire.EventConsumer, session, project string) error {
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
	save := func() error {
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
	complete := func() error {
		if cp.Done == nil {
			cp.Done = make(map[string]bool)
		}
		for _, id := range cp.Pending {
			cp.Done[id] = true
		}
		cp.Pending, cp.Ticket = nil, nil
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
			return save()
		default:
			return nil
		}
	}
	var lines []conversationLine
	err := reader.MemoryLines(ctx, machine, session, since, func(id string, at time.Time, text string) {
		body := at.UTC().Format(time.RFC3339Nano) + " " + text
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(id+"\x00"+body)))
		if !cp.Done[hash] {
			lines = append(lines, conversationLine{hash, at, body})
		}
	})
	if err != nil {
		return err
	}
	ids, body, stamp, err := conversationBatch(lines, cp, time.Now())
	if err != nil || len(ids) == 0 {
		return err
	}
	if len(cp.Pending) == 0 {
		cp.Pending = ids
		if err := save(); err != nil {
			return err
		}
	}
	batch := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(ids, "."))))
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
	e, err := c.Get(ctx)
	reader, ok := c.host.(conversationReader)
	if err != nil || e == nil || !ok {
		return nil, nil
	}
	out := make(map[string][]string)
	for session, project := range selected {
		if project != "" {
			if !e.Store.ConversationProjectAllowed(project) || e.ArchiveHidden(kb.KindProject, project) {
				continue
			}
			if _, seen := out["project:"+project]; !seen {
				out["project:"+project] = e.Store.CurrentProjectDigests(project)
			}
		}
		if _, _, valid := reader.MemoryBinding(ctx, session, project); valid {
			out[ext.ExperimentalConversationSource(project, session)] = []string{project}
		}
	}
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
		return !trialSummary(e, selected, kbwire.DurableSourceRef{SourceID: kbwire.SourceID(ref)})
	}
}

func (c *Component) skipTrialSummary(e *kb.Engine, consumer kbwire.EventConsumer, ref kbwire.DurableSourceRef) bool {
	writer, ok := c.memoryRetainer.(conversationWriter)
	if !ok {
		return false
	}
	return trialSummary(e, writer.ConversationSources(consumer), ref)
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
		if person, found, err := e.Store.PersonStrict(id); err == nil && found {
			projects = person.Projects
		}
	case kb.KindChat:
		if chat, found, err := e.Store.ChatStrict(id); err == nil && found {
			projects = chat.Projects
		}
	case kb.KindTopic:
		if topic, found := e.Store.Topic(id); found {
			projects = topic.Projects
		}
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
