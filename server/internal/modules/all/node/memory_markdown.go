//go:build !persona_without_memory_markdown && !persona_core_only

package node

import (
	"context"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt/markdown"
)

func init() { markdown.ProvideWriter("memory-markdown", writeMarkdownMemory) }

func writeMarkdownMemory(ctx context.Context, files markdown.Operations, in markdown.Request) (kbdoc.MarkdownReceipt, error) {
	switch in.Op {
	case "managed-import":
		return files.Import(ctx, kbdoc.MarkdownImport{BaseRevision: in.ExpectedRevision, Writer: kbdoc.MarkdownWriter(in.Writer), Online: in.Online})
	case "managed-commit":
		return files.Commit(ctx, kbdoc.MarkdownCommit{
			BaseRevision: in.ExpectedRevision, Writer: kbdoc.MarkdownWriter(in.Writer), IdempotencyKey: in.OperationID,
			Files: []kbdoc.MarkdownFile{{Name: in.Name, Content: []byte(in.Content)}},
		})
	case "managed-handoff":
		return files.Handoff(ctx, kbdoc.MarkdownHandoff{BaseRevision: in.ExpectedRevision, From: kbdoc.MarkdownWriter(in.Writer), To: kbdoc.MarkdownWriter(in.TargetWriter)})
	case "managed-disable":
		return files.Disable(ctx, in.ExpectedRevision)
	case "managed-rollback":
		return files.Rollback(ctx, in.ExpectedRevision)
	default:
		return kbdoc.MarkdownReceipt{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "op", Message: "unknown managed memory operation"}
	}
}
