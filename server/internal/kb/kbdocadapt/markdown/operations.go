package markdown

import (
	"context"
	"os"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// Operations is the bounded file port handed to a loaded writer provider.
type Operations interface {
	Import(context.Context, kbdoc.MarkdownImport) (kbdoc.MarkdownReceipt, error)
	Commit(context.Context, kbdoc.MarkdownCommit) (kbdoc.MarkdownReceipt, error)
	Handoff(context.Context, kbdoc.MarkdownHandoff) (kbdoc.MarkdownReceipt, error)
	Disable(context.Context, int64) (kbdoc.MarkdownReceipt, error)
	Rollback(context.Context, int64) (kbdoc.MarkdownReceipt, error)
}

type request struct {
	Op               string `json:"op"`
	ExpectedRevision int64  `json:"expected_revision"`
	Online           bool   `json:"online"`
	Writer           string `json:"writer"`
	TargetWriter     string `json:"target_writer"`
	Name             string `json:"name"`
	Content          string `json:"content"`
	OperationID      string `json:"operation_id"`
}

// Request is the internal owner control request for a bound collection.
type Request = request

// Writer uses only logical names, collection revisions and the bounded file port.
type Writer func(context.Context, Operations, Request) (kbdoc.MarkdownReceipt, error)

var writers = moduleswitch.NewPort[Writer]("markdown")

// ProvideWriter binds the optional writer at binary composition time.
func ProvideWriter(module string, w Writer) { writers.Provide(module, w) }

// Run keeps the compatibility reads available even without an installed writer.
func (a *MarkdownAdapter) Run(ctx context.Context, in Request) (any, error) {
	return a.RunWithSwitch(ctx, moduleswitch.Set{}, in)
}

// RunWithSwitch applies the node's currently announced module switch to writes.
func (a *MarkdownAdapter) RunWithSwitch(ctx context.Context, enabled moduleswitch.Set, in Request) (any, error) {
	switch in.Op {
	case "managed-snapshot":
		return a.Snapshot(ctx)
	case "managed-read":
		return a.Read(ctx, in.Name)
	}
	writer, ok := writers.Get(enabled)
	if !ok {
		return nil, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "managed Markdown writer is unavailable"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	unlock, err := a.LockWrites()
	if err != nil {
		return nil, err
	}
	defer unlock()
	return writer(ctx, a, in)
}

// LockWrites serializes legacy and managed writers across processes.
func (a *MarkdownAdapter) LockWrites() (func(), error) {
	if err := a.ensureRoot(); err != nil {
		return nil, err
	}
	root, err := a.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	lock, err := root.OpenFile(markdownStateDir+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockWriterFile(lock); err != nil {
		lock.Close()
		return nil, markdownConflict("writer", "another process holds the Markdown writer lock")
	}
	return func() { lock.Close() }, nil
}
