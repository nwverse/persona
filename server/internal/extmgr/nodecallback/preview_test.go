package nodecallback

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPreviewDeniesWritesAndUnknownCallbacks(t *testing.T) {
	ctx := connector.WithDryRunOnly(t.Context())
	for _, method := range []string{"assistant.entries.write", "assistant.entries.withdraw", "kb.write", "kb.update", "kb.put_doc", "storage.transaction", "hub.call", "extension.call", "notify.compat", "secrets.put", "storage.queue.claim", "future.read"} {
		var denied *rpc.Error
		if err := CheckPreview(ctx, method); !errors.As(err, &denied) || denied.Code != extension.CodePermissionDenied {
			t.Errorf("%s: %v", method, err)
		}
		if CheckPreview(t.Context(), method) != nil {
			t.Fatalf("restriction leaked: %s", method)
		}
	}
	for _, method := range []string{"assistant.entries.list", "assistant.rulebooks.list", "kb.get"} {
		if err := CheckPreview(ctx, method); err != nil {
			t.Errorf("read cannot reach normal scope check: %v", err)
		}
	}
}
