package kbtools

import (
	"context"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
)

type queryRecordingReader struct {
	queries []string
}

func (r *queryRecordingReader) PrimaryMemoryConfigured() bool { return true }
func (r *queryRecordingReader) PrimaryMemorySceneReads(_ context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	r.queries = append(r.queries, p.Query)
	return nil
}

var _ memorySearchReader = (*queryRecordingReader)(nil)

func TestMainFactsStripsQuotedReplyFromRetrievalOnly(t *testing.T) {
	r := &queryRecordingReader{}
	c := NewWithSync(newHost(t), r)
	q := "> Comment on the alarm:\n> the old alert fired at night\n\nwhere is the alarm configured?"
	c.MainFacts(WithMemoryPersonal(t.Context(), true), q, nil)
	if len(r.queries) != 1 {
		t.Fatalf("primary reads=%d, want 1", len(r.queries))
	}
	if r.queries[0] != "where is the alarm configured?" {
		t.Fatalf("retrieval query = %q", r.queries[0])
	}
}

func TestMainFactsCredentialInQuotedReplyStillScreened(t *testing.T) {
	r := &queryRecordingReader{}
	c := NewWithSync(newHost(t), r)
	q := "> quoted text with access token abcdef123456\n\nwhere is the alarm configured?"
	c.MainFacts(WithMemoryPersonal(t.Context(), true), q, nil)
	if len(r.queries) != 0 {
		t.Fatalf("quoted credential reached reader: %v", r.queries)
	}
}

func TestSearchRecallStripsQuotedReply(t *testing.T) {
	h := newHost(t)
	r := &queryRecordingReader{}
	c := NewWithSync(h, r)
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	q := "> old alarm details\n\nwhere is the alarm configured?"
	c.searchRecall(ctx, h.e, q, "", true, 10)
	if len(r.queries) != 1 || r.queries[0] != "where is the alarm configured?" {
		t.Fatalf("queries=%v", r.queries)
	}
}

func TestPrepareHandoffStripsQuotedReply(t *testing.T) {
	h := newHost(t)
	r := &queryRecordingReader{}
	c := NewWithSync(h, r)
	q := "> old deployment note\n\nprepare the handoff"
	c.PrepareHandoff(t.Context(), q, "", "", func(context.Context) bool { return true })
	if len(r.queries) != 1 || r.queries[0] != "prepare the handoff" {
		t.Fatalf("handoff queries=%v", r.queries)
	}
}
