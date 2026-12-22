package localext

import (
	"context"
	"errors"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

const ManagedMemoryWriteRefusal = "managed memory is read-only to runtimes; submit a revisioned memory commit"

// ManagedMemoryMode reports whether a filesystem collection has crossed the
// legacy-to-managed handoff. An unreadable marker keeps legacy writers off.
func ManagedMemoryMode(dir string) bool {
	if dir == "" {
		return false
	}
	adapter := NewMarkdownAdapter(dir)
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	state, err := adapter.loadState()
	return err != nil || (state != nil && state.Mode != kbdoc.MarkdownLegacy)
}

// ManagedMemoryOp is the node-free operation core for the managed memory RPC.
func ManagedMemoryOp(dir string, a MemoryOp) (any, error) {
	if dir == "" {
		return nil, errors.New("managed memory directory is unavailable")
	}
	adapter := NewMarkdownAdapter(dir)
	ctx := context.Background()
	switch a.Op {
	case "managed-snapshot":
		return adapter.Snapshot(ctx)
	case "managed-import":
		return adapter.Import(ctx, kbdoc.MarkdownImport{BaseRevision: a.ExpectedRevision, Writer: kbdoc.MarkdownWriter(a.Writer), Online: a.Online})
	case "managed-commit":
		return adapter.Commit(ctx, kbdoc.MarkdownCommit{
			BaseRevision: a.ExpectedRevision,
			Writer:       kbdoc.MarkdownWriter(a.Writer),
			Files:        []kbdoc.MarkdownFile{{Name: a.Name, Content: []byte(a.Content)}},
		})
	case "managed-handoff":
		return adapter.Handoff(ctx, kbdoc.MarkdownHandoff{BaseRevision: a.ExpectedRevision, From: kbdoc.MarkdownWriter(a.Writer), To: kbdoc.MarkdownWriter(a.TargetWriter)})
	case "managed-disable":
		return adapter.Disable(ctx, a.ExpectedRevision)
	case "managed-rollback":
		return adapter.Rollback(ctx, a.ExpectedRevision)
	default:
		return nil, errors.New("unknown managed memory op " + a.Op)
	}
}
