// Package kbtoolstest supplies memory providers for tool and dispatch tests.
//
//persona:layer testkit
package kbtoolstest

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/proto"
)

// AssertMemoryOffTools checks discovery against the original localized search contract.
func AssertMemoryOffTools(t testing.TB, assistant, worker []proto.Tool, search proto.Tool) {
	t.Helper()
	if slices.ContainsFunc(assistant, func(tool proto.Tool) bool { return tool.Name == "memory_remember" }) {
		t.Fatal("disabled writer listed")
	}
	i := slices.IndexFunc(worker, func(tool proto.Tool) bool { return tool.Name == search.Name })
	if i < 0 {
		t.Fatalf("missing worker tool %s", search.Name)
	}
	got := worker[i]
	if got.Description != search.Description || !bytes.Equal(got.InputSchema, search.InputSchema) || bytes.Contains(got.InputSchema, []byte(`"memory"`)) {
		t.Fatal("default worker search changed")
	}
}

type WorkerReader struct {
	platformtest.GuestExt
	entries []wire.MemoryEntry
}

func (*WorkerReader) PrimaryMemoryConfigured() bool { return true }
func (*WorkerReader) WorkerMemoryWritable() bool    { return true }
func (r *WorkerReader) PrimaryMemorySceneReads(_ context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, private bool) []extmgr.MemorySourceRead {
	if private {
		panic("worker asked for private data")
	}
	return []extmgr.MemorySourceRead{{Extension: "sample", Contribution: "memory", Dataset: "test", SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: r.entries}}}}
}

// Load deliberately returns both private and shared entries to test the host boundary.
func (reader *WorkerReader) Load(t *testing.T, ctx context.Context, k *knowledge.Component, write func(context.Context, string, json.RawMessage) (string, error)) {
	t.Helper()
	owner := kbtools.WithMemoryPersonal(kbrel.WithCaller(ctx, kbrel.Caller{Known: true}), true)
	owner = kbtools.WithWriteInspect(owner, func(string) ([]string, error) { return nil, nil })
	for _, args := range []string{`{"text":"Private synthesis"}`, `{"text":"Shared synthesis","visibility":"shared_with_workers"}`} {
		if _, err := write(owner, "memory_remember", json.RawMessage(args)); err != nil {
			t.Fatal(err)
		}
	}
	e, err := k.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	events, err := e.Store.SourceEventReceipts(0, 10)
	if err != nil || len(events) != 2 {
		t.Fatal(err, len(events))
	}
	for _, event := range events {
		ref := event.SourceRefs[0]
		_, raw, _, err := e.Store.ReadRememberRef(ref)
		if err != nil {
			t.Fatal(err)
		}
		reader.entries = append(reader.entries, wire.MemoryEntry{ID: string(ref.DocID), Text: string(raw), SourceRef: string(ref.SourceID), Status: "active", Layer: "fact"})
	}

}

type SceneReader struct {
	Configured bool
	Budget     time.Duration
	Asked      []wire.MemoryEntriesParams
	Scene      []extmgr.MemorySourceRead
}

func (*SceneReader) MemorySourcesGeneration() uint64 { return 1 }
func (*SceneReader) MemorySourceReads(context.Context, extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	return nil
}
func (r *SceneReader) MemorySceneConfigured() bool { return r.Configured }
func (r *SceneReader) MemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	r.Asked = append(r.Asked, p)
	deadline, _ := ctx.Deadline()
	r.Budget = time.Until(deadline)
	return r.Scene
}
