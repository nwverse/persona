package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestMemoryPurgeUnrelatedArtifactKeepsPrimaryAvailable(t *testing.T) {
	h, _, binding := retainTestManager(t)
	h.extensions.memory.replaceEngines(retainConfig(binding))
	ctx := t.Context()
	consumer := h.MemoryRetainConsumer()
	event, material := retainEvent(1, "event-1", "synthetic archive revision")
	if err := h.RetainMemorySource(ctx, consumer, event, material, reserveTestRetain); err != nil {
		t.Fatal(err)
	}
	read := func() MemorySourceRead {
		reads := h.PrimaryMemorySceneReads(ctx, memoryTestBounds(), wire.MemoryEntriesParams{Query: "examples"}, true)
		if len(reads) != 1 {
			t.Fatalf("expected one primary read, got %+v", reads)
		}
		return reads[0]
	}
	st := memorypurge.StoreOf(h.store)
	intent, err := memorypurge.Accept(ctx, st, "forget-one-note", assistantwire.PurgeSelector{
		Artifact: &assistantwire.PurgeArtifact{ID: "note", Machine: "example", Scope: "default", Name: "note.md"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(); !errors.Is(got.Err, memorypurge.ErrRevoked) {
		t.Fatalf("fence not held before cleanup: %+v", got)
	}
	if _, err := memorypurge.ArtifactDone(ctx, st, intent.Tombstone); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		h.retryMemoryPurges(ctx, st)
		if got := read(); got.Err != nil || len(got.Pages) == 0 || got.Pages[0].Entries[0].Text != "assistant-only v2 pool" {
			t.Fatalf("primary failed to recall its scoped data: %+v", got)
		}
		if err := h.RetainMemorySource(ctx, consumer, event, material, reserveTestRetain); err != nil {
			t.Fatalf("primary failed to retain: %v", err)
		}
	}
	ledger, err := memorypurge.Load(ctx, st)
	grant, _ := h.memoryRetainGrant()
	legacy := grant.target
	legacy.Dataset = binding.Contribution
	if err != nil || memorypurge.TargetBlocked(ledger, grant.target) || !memorypurge.TargetBlocked(ledger, legacy) {
		t.Fatalf("scoped and legacy fences did not settle independently: %v %+v", err, ledger.Intents)
	}
}

type archivePurgeTestStore struct {
	*retainTrustTestStore
	candidates []kbwire.RetainPurgeCandidate
}

func (s *archivePurgeTestStore) KBRetainPurgeCandidates(context.Context, kbwire.EventConsumer, []string) ([]kbwire.RetainPurgeCandidate, error) {
	return s.candidates, nil
}

func TestMemoryPurgeArchiveVerifiesTargetBeforeReopen(t *testing.T) {
	h, store, binding := retainTestManager(t)
	selected := kbwire.RetainPurgeChat{ChatID: "example-one", SourceID: "source-one", SourceEpoch: "epoch-one"}
	other := selected
	other.SourceID, other.SourceEpoch = "unrelated-source", "earlier-epoch"
	h.store = &archivePurgeTestStore{retainTrustTestStore: store, candidates: []kbwire.RetainPurgeCandidate{
		{RetainPurgeChat: selected, StreamID: "archive", Day: "2026-01-01", Revision: 12},
		{RetainPurgeChat: other, StreamID: "archive", Day: "2026-01-02", Revision: 15},
	}}
	h.extensions.memory.replaceEngines(retainConfig(binding))
	grant, _ := h.memoryRetainGrant()
	coord := retainSourceCoordinate("archive", selected.SourceID, selected.SourceEpoch, "2026-01-01", 12)
	docID := "doc-" + retainIdentity(coord.ID, coord.Segment)
	var saved memoryPurgeResult
	var purgeCalls, inspectCalls int
	var absent bool
	h.extensions.memory.caller = func(string) memoryCaller {
		return memoryEngineCaller(func(_ context.Context, method string, params, out any) error {
			var v any
			switch method {
			case "memory.purge":
				purgeCalls++
				p := params.(memoryPurgeRequest)
				if p.Source != coord || p.DatasetID != binding.Dataset || p.OwnerID != binding.OwnerID || p.Visibility != kbwire.RetainArchiveVisibility {
					t.Fatalf("purge escaped its scope: %+v", p)
				}
				if saved.ID != "" && saved.ID != p.PurgeID {
					t.Fatal("pending purge lost its operation ID")
				}
				saved = memoryPurgeResult{ID: p.PurgeID, Status: "pending", DocumentID: docID, Revision: coord.Revision, Pending: []string{"document_delete_readback"}}
				if purgeCalls > 1 {
					saved.Status, saved.Pending = "complete", nil
					saved.Verified = []string{"document_404", "facts_404", "observations_404", "mental_models_and_history_404", "strict_recall_empty", "operations_absent"}
				}
				v = saved
			case "memory.receipt":
				if saved.ID == "" {
					return &rpc.Error{Code: "forbidden"}
				}
				v = saved
			case "memory.inspect":
				inspectCalls++
				if absent {
					return &rpc.Error{Code: "forbidden"}
				}
				v = map[string]any{"source": coord}
			default:
				t.Fatalf("unexpected RPC %q", method)
			}
			raw, err := json.Marshal(v)
			*out.(*json.RawMessage) = raw
			return err
		})
	}
	ctx := t.Context()
	st := memorypurge.StoreOf(h.store)
	i, err := memorypurge.Accept(ctx, st, "forget-archive", assistantwire.PurgeSelector{Source: "example"}, []assistantwire.PurgeTarget{grant.target})
	if err != nil {
		t.Fatal(err)
	}
	if err := memorypurge.PrepareArchive(ctx, st, i.Tombstone, []kbwire.RetainPurgeChat{selected}); err != nil {
		t.Fatal(err)
	}
	if i, err = memorypurge.ArchiveDone(ctx, st, i.Tombstone, assistantwire.KBForgotten{Chats: 1}); err != nil {
		t.Fatal(err)
	}
	for _, verified := range []bool{false, false, true} {
		absent = verified
		i, err = memorypurge.ResumeEngines(ctx, st, i, h.resolvePurgeEngine)
		l, loadErr := memorypurge.Load(ctx, st)
		if err != nil || loadErr != nil || memorypurge.TargetBlocked(l, grant.target) == verified {
			t.Fatalf("want primary verified=%t, receipts=%+v, purge=%v load=%v", verified, i.Receipts, err, loadErr)
		}
	}
	if purgeCalls != 2 || inspectCalls != 3 {
		t.Fatalf("purge calls=%d, inspections=%d, receipts=%+v", purgeCalls, inspectCalls, i.Receipts)
	}
}
