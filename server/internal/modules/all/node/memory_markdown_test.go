//go:build !persona_without_memory_markdown && !persona_core_only

package node

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt/markdown"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func init() { want = append(want, "memory-markdown") }

func TestMarkdownWriterFollowsHubSwitchAndKeepsReads(t *testing.T) {
	store := markdown.NewMarkdownAdapter(t.TempDir())
	ctx := t.Context()
	importReq := markdown.Request{Op: "managed-import", Online: true}
	legacyHub := moduleswitch.FromFeatures(nil, []string{"memory-markdown"})
	if _, err := store.RunWithSwitch(ctx, legacyHub, importReq); err != nil {
		t.Fatal(err)
	}
	off := moduleswitch.FromFeatures([]string{moduleswitch.Marker}, []string{"memory-markdown"})
	if _, err := store.RunWithSwitch(ctx, off, importReq); kbdoc.ErrorCodeOf(err) != kbdoc.CodeUnavailable {
		t.Fatalf("write after hub switch-off = %v", err)
	}
	got, err := store.RunWithSwitch(ctx, off, markdown.Request{Op: "managed-snapshot"})
	if err != nil || got.(kbdoc.MarkdownSnapshot).Mode != kbdoc.MarkdownManaged {
		t.Fatalf("read after hub switch-off = %v, %v", got, err)
	}
}
