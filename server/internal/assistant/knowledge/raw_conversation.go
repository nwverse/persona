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

// A stable document per authorized conversation. Each replacement has its
// own durable operation and revision, independent of the trial batch cursor.
type rawDialog struct {
	EnabledAt                  time.Time
	DeliveredFrom, PendingFrom time.Time
	Revision                   kbwire.EventPosition
	Delivered, Pending         string
	Ticket                     *kbwire.RetainSubmitted
	Retry                      time.Time
}

func (c *Component) rawConversation(ctx context.Context, e *kb.Engine, reader originalReader, writer conversationWriter, consumer kbwire.EventConsumer, session, project, machine string, binding time.Time, opt kbwire.RawSourceOptions, progress func()) error {
	st := memorypurge.StoreOf(c.host.Store())
	key := conversationKey(consumer, project, session)
	source := ext.ExperimentalConversationSource(project, session)
	var cp rawDialog
	if _, err := st.Setting(ctx, key+".original", &cp); err != nil {
		return err
	}
	save := func() error {
		return memorypurge.CommitWork(ctx, func() error {
			_, err := st.UpdateSetting(ctx, key+".original", func(json.RawMessage) (json.RawMessage, error) { return json.Marshal(cp) })
			return err
		})
	}
	if cp.EnabledAt.IsZero() {
		cp.EnabledAt = time.Now().UTC()
		if c.rawScan != nil {
			cp.EnabledAt = c.rawScan.enabled
		}
		if err := save(); err != nil {
			return err
		}
	}
	since := cp.EnabledAt
	if opt.Start != "" {
		date, err := time.Parse(time.DateOnly, opt.Start)
		if err != nil {
			return err
		}
		since = date
	}
	if binding.After(since) {
		since = binding
	}
	if time.Now().Before(cp.Retry) {
		return nil
	}
	complete := func() error {
		cp.Delivered, cp.Pending, cp.Ticket = cp.Pending, "", nil
		cp.DeliveredFrom = cp.PendingFrom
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
			cp.Retry = time.Now().Add(time.Hour)
			return save()
		default:
			return nil
		}
	}
	var cursor kbwire.ConversationCursor
	var lines []kbwire.ConversationLine
	seen := map[kbwire.ConversationLineID]bool{}
	size := 0
	for {
		w, err := reader.MemoryWindow(ctx, machine, session, project, since, cursor, func([]kbwire.ConversationLine) bool { progress(); return true })
		if err != nil {
			return err
		}
		for _, line := range w.Lines {
			if line.At.Before(since) || seen[line.ID] || line.Text == "" || (!line.User && !strings.HasPrefix(line.Text, "Assistant: ")) {
				continue
			}
			seen[line.ID] = true
			lines = append(lines, line)
			size += len(line.Text) + 40
			if size > kbwire.RetainContentMost {
				return kbwire.ErrSourceEventGap
			}
		}
		if !w.More {
			if w.Working {
				return nil
			}
			break
		}
		if cursor == w.End {
			return kbwire.ErrSourceEventGap
		}
		cursor = w.End
		progress()
	}
	if len(lines) == 0 {
		return nil
	}
	slices.SortStableFunc(lines, func(a, b kbwire.ConversationLine) int { return a.At.Compare(b.At) })
	if time.Since(lines[len(lines)-1].At) < chatRetainWindow {
		return nil
	}
	var text strings.Builder
	for _, l := range lines {
		fmt.Fprintln(&text, l.At.UTC().Format(time.RFC3339Nano), l.Text)
	}
	body := text.String()
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	if cp.Delivered == digest && cp.Pending == "" {
		c.rawCaughtUp.Store(key, originalGrant(opt, binding))
		if rows, ok := c.rawInventory.Load(consumer); ok {
			c.rawChecked.Store(key, rows.(map[string]kbwire.OriginalConversation)[session])
		}
		c.conversationHealth.Store(key+".original", conversationHealth{ready: true, purges: memorypurge.Revision()})
		return nil
	}
	historical := lines[0].At.Before(cp.EnabledAt) && (cp.Delivered == "" || lines[0].At.Before(cp.DeliveredFrom))
	if historical && c.rawScan != nil && c.rawScan.preview {
		c.rawScan.count++
		c.rawScan.cents += rawCost(len(body), opt.Rate)
		return nil
	}
	if historical && (opt.Rate <= 0 || opt.Rate > 100000000 || opt.Daily <= 0) {
		return errRetainBackoff
	}
	if cp.Pending != digest {
		if cp.Pending != "" {
			op := conversationOperation(consumer, source, "session", cp.operation())
			status, err := writer.PollMemoryRetain(ctx, consumer, kbwire.RetainSubmitted{Operation: op, Project: project, Reconcile: true})
			if err != nil {
				return err
			}
			if status == "complete" {
				return complete()
			}
			if status != "absent" && status != "failed" && status != "cancelled" {
				return nil
			}
		}
		cp.Revision++
		cp.Pending = digest
		cp.PendingFrom = lines[0].At
		if historical {
			c.host.Logf("kb: original conversation estimate: %d US cents", rawCost(len(body), opt.Rate))
		}
		return save()
	}
	if !c.rawSend.TryLock() {
		return errRetainBackoff
	}
	defer c.rawSend.Unlock()
	if historical {
		if err := c.rawReserve(ctx, consumer, rawCost(len(body), opt.Rate), opt.Daily); err != nil {
			return err
		}
	}
	ref := kbwire.DurableSourceRef{Kind: "conversation", SourceID: kbwire.SourceID(source), SourceEpoch: "raw-v1:conversation", Day: "session", ChatID: kbwire.ArchiveChatID(source), ObservedAt: lines[0].At.UTC(), Digest: digest}
	ev := kbwire.DurableEvent{StreamID: kbwire.EventStreamID(source), EventID: kbwire.SourceEventID(cp.operation()), Position: cp.Revision, Kind: kbwire.SourceUpdated, SourceRefs: []kbwire.DurableSourceRef{ref}, ObservedAt: ref.ObservedAt}
	m := kbwire.RetainMaterial{Project: project, Ref: ref, Content: body, Categories: []string{}, Context: "Conversation"}
	err := c.memoryRetainer.RetainMemorySource(ctx, consumer, ev, m, func() (func(), error) {
		if c.rawOptions(consumer) != opt || excludedProject(opt, project) || project != "" && e.ArchiveHidden(kb.KindProject, project) {
			return nil, kbwire.ErrRetainClassificationChanged
		}
		b, ok := reader.OriginalConversations(ctx, session)[session]
		if !ok || b.Machine != machine || b.Project != project || !b.Since.Equal(binding) {
			return nil, kbwire.ErrRetainClassificationChanged
		}
		return e.Store.ReserveRetainDispatch(m)
	})
	if err == nil {
		return complete()
	}
	if !errors.As(err, &cp.Ticket) {
		cp.Retry = time.Now().Add(5 * time.Minute)
	}
	return save()
}

func (cp rawDialog) operation() string {
	return batchIdentity([]string{"original", fmt.Sprint(cp.Revision), cp.Pending})
}
