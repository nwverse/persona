package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type archiveMemoryPurge struct {
	manager *Manager
	grant   memoryRetainGrant
}

func (a archiveMemoryPurge) Purge(ctx context.Context, t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget) (assistantwire.PurgeReceipt, error) {
	matched, remaining, err := a.run(ctx, t, target, false)
	return assistantwire.PurgeReceipt{Target: target, ID: t.ID, Epoch: t.Epoch, Matched: matched, Removed: matched - remaining,
		Pending: remaining, Operation: "archive-purge-" + retainIdentity(string(t.ID), target.Installation, target.Dataset)}, err
}

func (a archiveMemoryPurge) Readback(ctx context.Context, t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget) (assistantwire.PurgeReadback, error) {
	_, remaining, err := a.run(ctx, t, target, true)
	return assistantwire.PurgeReadback{Target: target, ID: t.ID, Epoch: t.Epoch, Checkpoint: t.Epoch, Remaining: remaining}, err
}

func (a archiveMemoryPurge) run(ctx context.Context, t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget, readback bool) (int, int, error) {
	h, grant := a.manager, a.grant
	if grant.target != target {
		return 0, 0, memorypurge.ErrConflict
	}
	l, err := memorypurge.Load(ctx, memorypurge.StoreOf(h.store))
	if err != nil {
		return 0, 0, err
	}
	i, found := l.Intents[t.ID]
	if !found || i.Tombstone.Epoch != t.Epoch || !i.LocalSettled() {
		return 0, 0, memorypurge.ErrReadback
	}
	// Node memory files have no route into the archive retain grant.
	if i.Tombstone.Selector.Artifact != nil {
		return 0, 0, nil
	}
	if i.ArchiveScope == nil {
		return 0, 0, memorypurge.ErrReadback
	}
	docs, err := a.documents(ctx, i.ArchiveScope.Chats)
	if err != nil || len(docs) == 0 {
		return 0, 0, err
	}
	return a.runDocuments(ctx, t, docs, readback)
}

func (a archiveMemoryPurge) documents(ctx context.Context, chats []kbwire.RetainPurgeChat) ([]memoryRetainSourceRef, error) {
	if len(chats) == 0 {
		return nil, nil
	}
	store, ok := a.manager.store.(interface {
		KBRetainPurgeCandidates(context.Context, kbwire.EventConsumer, []string) ([]kbwire.RetainPurgeCandidate, error)
	})
	if !ok {
		return nil, memorypurge.ErrUnavailable
	}
	ids := make([]string, 0, len(chats))
	selected := make(map[kbwire.RetainPurgeChat]bool)
	for _, chat := range chats {
		ids = append(ids, string(chat.ChatID))
		selected[chat] = true
		if chat.SourceEpoch == "" {
			chat.SourceEpoch = "summary"
		}
		chat.SourceID = kbwire.SourceID("chat:" + string(chat.ChatID))
		selected[chat] = true
	}
	candidates, err := store.KBRetainPurgeCandidates(ctx, a.grant.consumer, ids)
	if err != nil {
		return nil, err
	}
	docs := make([]memoryRetainSourceRef, 0, len(candidates))
	for _, c := range candidates {
		if selected[c.RetainPurgeChat] {
			docs = append(docs, retainSourceCoordinate(c.StreamID, c.SourceID, c.SourceEpoch, c.Day, c.Revision))
		}
	}
	return docs, nil
}

type memoryPurgePartition struct {
	Contribution    string `json:"contribution"`
	ContractVersion int    `json:"contract_version"`
	OwnerID         string `json:"owner_id"`
	SpaceID         string `json:"space_id"`
	DatasetID       string `json:"dataset_id"`
}

type memoryPurgeAccess struct {
	memoryPurgePartition
	Scopes     []memoryRetainScope `json:"scope"`
	Visibility []string            `json:"visibility"`
}

type memoryPurgeRequest struct {
	memoryPurgePartition
	PurgeID    string                `json:"purge_id"`
	Source     memoryRetainSourceRef `json:"source"`
	Scope      memoryRetainScope     `json:"scope"`
	Visibility string                `json:"visibility"`
}

type memoryPurgeResult struct {
	ID         string   `json:"operation_id"`
	Status     string   `json:"status"`
	DocumentID string   `json:"document_id"`
	Revision   uint64   `json:"revision"`
	Verified   []string `json:"verified"`
	Pending    []string `json:"pending"`
}

type archivePurgeRun struct {
	ctx        context.Context
	caller     memoryCaller
	access     memoryPurgeAccess
	authorized bool
}

var memoryPurgeReadbacks = [...]string{"document_404", "facts_404", "observations_404", "mental_models_and_history_404", "strict_recall_empty", "operations_absent"}

func (a archiveMemoryPurge) runDocuments(ctx context.Context, t assistantwire.PurgeTombstone, docs []memoryRetainSourceRef, readback bool) (int, int, error) {
	ps, b := a.manager.extensions, a.grant.binding
	hp := ps.runtimeAt(b.Extension)
	if !memoryRuntimeEpoch(hp, a.grant.epoch) {
		return 0, 0, errMemorySourceChanged
	}
	caller, gen, _, err := ps.memory.processCaller(hp, b.Extension, ctx)
	if err != nil {
		return 0, 0, err
	}
	current := func() bool {
		return !a.manager.isMember() && ps.memory.engineConfig() == a.grant.config && ps.memorySourceCurrent(b.Extension, hp, a.grant.epoch, gen)
	}
	// Bound each RPC independently so an installed engine can resume pending work.
	ctx = host.WithCallTimeout(ctx, 30*time.Second)
	r := archivePurgeRun{ctx: ctx, caller: fencedMemoryCaller{caller, current}, access: memoryPurgeAccess{
		memoryPurgePartition: memoryPurgePartition{b.Contribution, memoryContractVersion, b.OwnerID, "main", b.Dataset},
		Scopes:               []memoryRetainScope{{Kind: "global", ID: "main"}}, Visibility: []string{kbwire.RetainArchiveVisibility},
	}}
	for n, doc := range docs {
		done, err := r.settle(t, doc, readback)
		if err != nil || !done {
			return len(docs), len(docs) - n, err
		}
	}
	if !current() {
		return 0, 0, errMemorySourceChanged
	}
	return len(docs), 0, nil
}

func (r *archivePurgeRun) settle(t assistantwire.PurgeTombstone, doc memoryRetainSourceRef, readback bool) (bool, error) {
	documentID := "doc-" + retainIdentity(doc.ID, doc.Segment)
	operationID := "purge-" + retainIdentity(string(t.ID), documentID)
	var receipt memoryPurgeResult
	err := r.call("memory.receipt", struct {
		memoryPurgeAccess
		OperationID string `json:"operation_id"`
	}{r.access, operationID}, &receipt)
	if err != nil && !memoryPurgeDenied(err) {
		return false, err
	}
	if err == nil {
		complete, err := verifyMemoryPurgeResult(receipt, operationID, documentID, doc.Revision)
		r.authorized = err == nil
		if err != nil || (complete && !readback) || (!complete && readback) {
			return complete, err
		}
	}
	if err != nil || readback {
		absent, err := r.documentAbsent(doc, documentID)
		if err != nil || absent || readback {
			return absent, err
		}
	}
	params := memoryPurgeRequest{r.access.memoryPurgePartition, operationID, doc, r.access.Scopes[0], r.access.Visibility[0]}
	var result memoryPurgeResult
	if err := r.call("memory.purge", params, &result); err != nil {
		return false, err
	}
	return verifyMemoryPurgeResult(result, operationID, documentID, doc.Revision)
}

func (r *archivePurgeRun) documentAbsent(doc memoryRetainSourceRef, documentID string) (bool, error) {
	var result struct {
		Source memoryRetainSourceRef `json:"source"`
	}
	err := r.call("memory.inspect", struct {
		memoryPurgeAccess
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}{r.access, "document", documentID}, &result)
	if memoryPurgeDenied(err) {
		if r.authorized {
			return true, nil
		}
		// Inspect also returns forbidden when the partition itself is wrong.
		// Require a separate scoped read to authorize absence in this dataset.
		var read struct {
			Candidates []json.RawMessage `json:"candidates"`
			Degraded   string            `json:"degraded"`
		}
		err = r.call("memory.recall", struct {
			memoryPurgeAccess
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}{r.access, "Confirm access to the archive dataset.", 1}, &read)
		if err != nil {
			return false, err
		}
		if read.Candidates == nil || read.Degraded != "" {
			return false, memorypurge.ErrReadback
		}
		r.authorized = true
		return true, nil
	}
	if memoryPurgeCode(err, "conflict") {
		// The engine tracks the document but holds no verified copy, such as a partial write.
		r.authorized = true
		return false, nil
	}
	if err == nil && (result.Source.ID != doc.ID || result.Source.Segment != doc.Segment || result.Source.Revision == 0 || result.Source.Revision > doc.Revision) {
		err = ErrMemoryResponseInvalid
	}
	if err == nil {
		r.authorized = true
	}
	return false, err
}

func (r archivePurgeRun) call(method string, params, result any) error {
	var raw json.RawMessage
	if err := r.caller.Call(r.ctx, method, params, &raw); err != nil {
		return err
	}
	maxResponse := memoryMethodMaxResponseByte
	if method == "memory.inspect" {
		// Inspect can echo the document, including JSON escapes for every byte.
		maxResponse += 6 * kbwire.RetainContentMost
	}
	if len(raw) > maxResponse || decodeMemoryMethod(raw, result) != nil {
		return ErrMemoryResponseInvalid
	}
	return nil
}

func memoryPurgeDenied(err error) bool { return memoryPurgeCode(err, "forbidden") }

func memoryPurgeCode(err error, code string) bool {
	var remote *rpc.Error
	return errors.As(err, &remote) && remote.Code == code
}

func verifyMemoryPurgeResult(r memoryPurgeResult, operation, document string, revision uint64) (bool, error) {
	if r.ID != operation || r.DocumentID != document || r.Revision == 0 || r.Revision > revision {
		return false, ErrMemoryResponseInvalid
	}
	if r.Status == "pending" {
		return false, nil
	}
	// The candidate revision grows while the retain queue passes the source's remaining events. A completed purge
	// leaves a tombstone for the whole document, so an earlier revision still settles it.
	if r.Status != "complete" || len(r.Pending) != 0 || slices.ContainsFunc(memoryPurgeReadbacks[:], func(check string) bool {
		return !slices.Contains(r.Verified, check)
	}) {
		return false, ErrMemoryResponseInvalid
	}
	return true, nil
}
