package approvaldurable

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable/approvalstore"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, whether the hub keeps the settings of prepared
// cards (not unless a test says so), a waiting window, a real cardbook for live prepared cards, and what the component
// asked of the rest of the assistant, kept in the order it asked.
type fakeHost struct {
	*platformtest.FakeBase
	hubKeeps     bool
	window       time.Duration
	cards        cardbook.Book
	journal      bool
	journalSteps JournalSteps
	recordEndErr error
	asked        []string
}

var _ Host = (*fakeHost)(nil)

func newFakeHost(t *testing.T) *fakeHost {
	return &fakeHost{FakeBase: platformtest.NewBase(t)}
}

func (h *fakeHost) collaborators() Option {
	return WithCollaborators(
		func() SourceExecutor { return h },
		func() MessageExecutor { return h },
		&h.cards,
		func() (JournalSteps, JournalPort) {
			if h.journalSteps != nil {
				return h.journalSteps, nil
			}
			return &fakeJournalSteps{h: h}, nil
		},
		func() HubSettingBridge {
			if !h.hubKeeps {
				return nil
			}
			return h
		},
		h.tellResolved,
		func() time.Duration { return h.window },
		func() time.Duration { return time.Second },
	)
}

func newTestComponent(h *fakeHost) *Component {
	return New(h, h.collaborators())
}

func (h *fakeHost) markLivePrepared(id string, created time.Time) {
	ix := proto.Interaction{ID: id, Kind: proto.IxPermission, CreatedAt: created, ExpiresAt: created.Add(time.Hour), Resumable: true}
	d, _ := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", json.RawMessage(`{}`))
	d = d.WithOccurrence(id, created, created.Add(time.Hour))
	p := cardbook.NewRetained(context.Background(), approvalops.Operation{Durable: &d}, &d, created.Add(time.Hour))
	h.cards.Register(cardbook.NewDraft(ix, created).Prepared(p), nil)
}

func (h *fakeHost) ApplyHubSetting(_ context.Context, interactionID string, _ proto.Resolution) (string, error) {
	h.asked = append(h.asked, "hub apply "+interactionID)
	return "applied", nil
}

func (h *fakeHost) PrepareOwnSetting(_ context.Context, call assistantwire.ToolCall, action, key string, value json.RawMessage, lang string) (string, string, func(context.Context) (string, error), error) {
	proposal, digest := "p", "dg"
	apply := func(context.Context) (string, error) {
		h.asked = append(h.asked, "own "+call.MachineID+"/"+call.SessionID+" "+action+" "+key+"="+string(value)+" "+lang+" "+proposal+" "+digest)
		return "ok", nil
	}
	return proposal, digest, apply, nil
}

func (h *fakeHost) BatchSettingsHooks(assistantwire.ToolCall) settings.BatchHooks {
	return settings.BatchHooks{}
}

func (h *fakeHost) DiscardHubSetting(_ context.Context, interactionID, status string) {
	h.asked = append(h.asked, "hub discard "+interactionID+" "+status)
}

func (h *fakeHost) SaveBinding(_ context.Context, meta json.RawMessage) (string, bool, error) {
	h.asked = append(h.asked, "repository "+string(meta))
	return "binding-view", false, nil
}

func (h *fakeHost) ExecuteMessageSend(_ context.Context, d approvalops.Durable, _ proto.Resolution) (string, error) {
	h.asked = append(h.asked, "send "+d.MachineID()+"/"+d.SessionID()+" "+d.InteractionID())
	return `{"sent":true}`, nil
}

func (h *fakeHost) DiscardMessageSend(_ context.Context, d approvalops.Durable, status string) {
	h.asked = append(h.asked, "discard send "+d.InteractionID()+" "+status)
}

func (h *fakeHost) ExecuteDurable(_ context.Context, d approvalops.Durable, _ proto.Resolution) (string, error) {
	h.asked = append(h.asked, "external sources "+d.InteractionID())
	return "", nil
}

func (h *fakeHost) RecordEndOccurrenceStrictBy(ix proto.Interaction, status, by string, _ *proto.Resolution) error {
	h.asked = append(h.asked, "end "+ix.ID+" "+status+" by "+by)
	return h.recordEndErr
}

func (h *fakeHost) tellResolved(done assistantwire.FleetResolved) {
	h.asked = append(h.asked, "resolved "+string(done.ID))
}

// fakeJournalSteps records the journal transitions the component drives; the
// port is nil because these tests do not run delivery.
type fakeJournalSteps struct {
	JournalSteps
	h *fakeHost
}

func (s *fakeJournalSteps) Finished(_ JournalPort, _ context.Context, ix proto.Interaction, status, _ string, finalized bool) JournalEntry {
	s.h.asked = append(s.h.asked, "journal "+ix.ID+" "+status+" "+map[bool]string{true: "finalized", false: "open"}[finalized])
	return JournalEntry{}
}

func (s *fakeJournalSteps) Record(_ platform.Base, _ context.Context, ix proto.Interaction) (JournalEntry, bool, error) {
	return JournalEntry{}, s.h.journal, nil
}

func (s *fakeJournalSteps) Aborted(_ JournalPort, ctx context.Context, ix proto.Interaction) {
	store, ok := s.h.Store().(settingStore)
	if !ok {
		return
	}
	var book JournalBook
	if err := book.Load(ctx, store); err == nil {
		_ = book.Aborted(ctx, store, ix)
	}
}

// extensions are the extensions' tools when they execute a durable approval themselves (extmgr.Manager).
type extensions struct{}

func (extensions) ExecuteDurableApproval(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	return "extension", nil
}

// The component is made from a Host and its wired collaborators. Its executors are its own families' and the wired
// collaborators'; the hub's settings have one only on a hub that keeps them, and the extensions' families only while
// the extensions execute them.
func TestNewTakesNoService(t *testing.T) {
	plain := newTestComponent(newFakeHost(t))
	for _, family := range []string{
		approvalops.FamilyAssistantSetting,
		approvalops.FamilyExternalSources,
		approvalops.FamilyRepositoryAdd,
		approvalops.FamilyMessageSend,
	} {
		if !plain.hasPreparedExecutor(family) {
			t.Errorf("no executor for %s", family)
		}
	}
	if plain.hasPreparedExecutor(approvalops.FamilyHubSetting) {
		t.Error("a hub that keeps no settings has an executor for them")
	}
	hubHost := newFakeHost(t)
	hubHost.hubKeeps = true
	if !newTestComponent(hubHost).hasPreparedExecutor(approvalops.FamilyHubSetting) {
		t.Error("no executor for the settings a hub keeps")
	}

	extFamilies := []string{approvalops.FamilyExtConnector, approvalops.FamilyExtSetting, approvalops.FamilyExtSubscription}
	c := newTestComponent(newFakeHost(t))
	c.SetExtensions(extensions{})
	for _, family := range extFamilies {
		entry, ok := c.preparedExecutorFor(family)
		if !ok {
			t.Fatalf("no executor for %s with the extensions on", family)
		}
		if got, _ := entry.execute(context.Background(), approvalops.Durable{}, proto.Resolution{}); got != "extension" {
			t.Fatalf("%s executed by %q, want the extensions", family, got)
		}
	}
	c.SetExtensions(nil)
	for _, family := range extFamilies {
		if c.hasPreparedExecutor(family) {
			t.Errorf("an executor for %s with the extensions off", family)
		}
	}
	if !c.hasPreparedExecutor(approvalops.FamilyMessageSend) {
		t.Error("turning the extensions off dropped an own family's executor")
	}
}

// TestNilCollaboratorsFailClosed locks fail-closed behavior for every optional
// collaborator when omitted or returning nil/non-positive values.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()
	created := time.Now().UTC().Truncate(time.Microsecond)
	expires := created.Add(time.Hour)
	ix, d := sendCard(t, "ix_nil_collab", created, expires)
	env, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("no options wired", func(t *testing.T) {
		h, st := storedHost(t)
		c := New(h)

		// Unwired external sources / message send / hub setting families have no executor and fail closed.
		for _, family := range []string{
			approvalops.FamilyExternalSources,
			approvalops.FamilyMessageSend,
			approvalops.FamilyHubSetting,
		} {
			if c.hasPreparedExecutor(family) {
				t.Errorf("family %s unexpectedly has executor without wired collaborator", family)
			}
		}
		if _, err := c.executeExternalSources(ctx, *d, allow()); !errors.Is(err, approvalops.ErrNotApplied) {
			t.Fatalf("executeExternalSources(nil) = %v, want ErrNotApplied", err)
		}
		if _, err := c.executeMessageSend(ctx, *d, allow()); !errors.Is(err, approvalops.ErrNotApplied) {
			t.Fatalf("executeMessageSend(nil) = %v, want ErrNotApplied", err)
		}
		c.discardMessageSend(ctx, *d, "denied") // must not panic
		hubD := BuildHubSetting(ix, "", "", "")
		if _, err := c.executeDurableHubSetting(ctx, *hubD, allow()); !errors.Is(err, approvalops.ErrNotApplied) {
			t.Fatalf("executeDurableHubSetting(nil) = %v, want ErrNotApplied", err)
		}
		c.discardDurableHubSetting(ctx, *hubD, "expired") // must not panic

		// Persist refuses message_send when its executor collaborator is unwired.
		if _, ok := c.Persist(ctx, ix, approvalops.Operation{Durable: d}); ok {
			t.Fatal("Persist succeeded for unwired message_send collaborator")
		}

		// Timings fall back safely: historyTimeout defaults to defaultHistoryTimeout; waitingWindow is 0 (no promotion).
		if got := c.historyTimeout(); got != defaultHistoryTimeout {
			t.Fatalf("historyTimeout() = %v, want %v", got, defaultHistoryTimeout)
		}
		if got := c.approvalWaitingWindow(); got != 0 {
			t.Fatalf("approvalWaitingWindow() = %v, want 0", got)
		}

		// LivePreparedCreatedAt returns false without cards book, and TellResolved is a safe no-op.
		if _, live := c.livePreparedCreatedAt(ix.ID); live {
			t.Fatal("livePreparedCreatedAt(nil cards) reported live")
		}
		c.tellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: created})

		// ReadForRestore fails closed with journalUnavailable when journal collaborator is unwired.
		st.rows[ix.ID] = preparedRow{state: approvalstore.PreparedApprovalPending, createdAt: created, expiresAt: expires, envelope: env}
		if _, err := c.ReadForRestore(ctx, st, ix); !errors.Is(err, journalUnavailable) {
			t.Fatalf("ReadForRestore(nil journal) err = %v, want journalUnavailable", err)
		}

		// finishJournal / abortJournal are nil-safe and never panic.
		c.finishJournal(ctx, ix, "failed", "uncertain", true)
		c.abortJournal(ctx, ix)

		// ReconcileInterrupted fails closed on executing rows even with nil cards/journal/tellResolved.
		st.rows[ix.ID] = preparedRow{state: approvalstore.PreparedApprovalExecuting, createdAt: created, envelope: env}
		c.ReconcileInterrupted(ctx)
		if got := st.rows[ix.ID].state; got != approvalstore.PreparedApprovalFailed {
			t.Fatalf("ReconcileInterrupted state = %q, want failed", got)
		}
	})

	t.Run("providers returning nil or non-positive values", func(t *testing.T) {
		h, st := storedHost(t)
		c := New(
			h,
			WithCollaborators(
				func() SourceExecutor { return nil },
				func() MessageExecutor { return nil },
				nil,
				func() (JournalSteps, JournalPort) { return nil, nil },
				func() HubSettingBridge { return nil },
				nil,
				func() time.Duration { return -time.Second },
				func() time.Duration { return 0 },
			),
		)

		if _, err := c.executeExternalSources(ctx, *d, allow()); !errors.Is(err, approvalops.ErrNotApplied) {
			t.Fatalf("executeExternalSources(nil return) = %v, want ErrNotApplied", err)
		}
		if _, err := c.executeMessageSend(ctx, *d, allow()); !errors.Is(err, approvalops.ErrNotApplied) {
			t.Fatalf("executeMessageSend(nil return) = %v, want ErrNotApplied", err)
		}
		c.discardMessageSend(ctx, *d, "denied")
		if c.hasPreparedExecutor(approvalops.FamilyHubSetting) {
			t.Fatal("hub setting executor active when hubBridgeOf returns nil")
		}
		hubD := BuildHubSetting(ix, "", "", "")
		if _, err := c.executeDurableHubSetting(ctx, *hubD, allow()); !errors.Is(err, approvalops.ErrNotApplied) {
			t.Fatalf("executeDurableHubSetting(nil return) = %v, want ErrNotApplied", err)
		}
		c.discardDurableHubSetting(ctx, *hubD, "expired")
		if got := c.historyTimeout(); got != defaultHistoryTimeout {
			t.Fatalf("historyTimeout(0) = %v, want %v", got, defaultHistoryTimeout)
		}
		if got := c.approvalWaitingWindow(); got != 0 {
			t.Fatalf("approvalWaitingWindow(-1s) = %v, want 0", got)
		}
		st.rows[ix.ID] = preparedRow{state: approvalstore.PreparedApprovalPending, createdAt: created, expiresAt: expires, envelope: env}
		if _, err := c.ReadForRestore(ctx, st, ix); !errors.Is(err, journalUnavailable) {
			t.Fatalf("ReadForRestore(nil journal return) err = %v, want journalUnavailable", err)
		}
		c.finishJournal(ctx, ix, "failed", "uncertain", true)
		c.abortJournal(ctx, ix)
	})
}
