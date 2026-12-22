package localext

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/kb/kbdocadapt/markdown"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

const ManagedMemoryWriteRefusal = "managed memory is read-only to runtimes; submit a revisioned memory commit"

// ManagedMemoryMode reports whether a filesystem collection has crossed the
// legacy-to-managed handoff. An unreadable marker keeps legacy writers off.
func ManagedMemoryMode(dir string) bool {
	if dir == "" {
		return false
	}
	return markdown.NewMarkdownAdapter(dir).Protected()
}

// LockLegacyMemoryWrite rechecks ownership after reserving the collection.
func LockLegacyMemoryWrite(dir, operation string) (func(), error) {
	switch operation {
	case "write", "edit", "delete", "delete-card", "dream-write", "dream-apply", "dream-undo":
		store := markdown.NewMarkdownAdapter(dir)
		unlock, err := store.LockWrites()
		if err != nil {
			return nil, err
		}
		if store.Protected() {
			unlock()
			return nil, errors.New(ManagedMemoryWriteRefusal)
		}
		return unlock, nil
	default:
		return func() {}, nil
	}
}

// ManagedMemoryOp is the node-free operation core for the managed memory RPC.
func ManagedMemoryOp(dir string, a MemoryOp, enabled moduleswitch.Set) (any, error) {
	if dir == "" {
		return nil, errors.New("managed memory directory is unavailable")
	}
	return markdown.NewMarkdownAdapter(dir).RunWithSwitch(context.Background(), enabled, markdown.Request{
		Op: a.Op, ExpectedRevision: a.ExpectedRevision, Writer: a.Writer, TargetWriter: a.TargetWriter,
		Online: a.Online, Name: a.Name, Content: a.Content, OperationID: a.OperationID,
	})
}
