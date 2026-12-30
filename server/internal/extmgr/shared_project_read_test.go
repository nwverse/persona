package extmgr

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
)

// The configured engine's own timeout_ms and byte trim sit between the worker
// search and the provider. Neither may cut the longer budget short or lose
// the provider's acknowledgement of the shared project grant.
func TestSharedProjectReadThroughConfiguredEngine(t *testing.T) {
	h, _ := extensionTestHub(t)
	const id = "qa-memory"
	installForTest(t, h, memoryEnginePackage(t, id, "shared"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := h.extensions.get(id).proc.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	binding := memoryTestBinding(t, h, id)
	binding.ShareQuery, binding.TimeoutMS = true, 100
	h.extensions.memory.ReplaceEngines(&memoryhost.Config{Primary: &binding, MaxBytes: binding.MaxBytes})
	delay := time.Duration(0)
	h.extensions.memory.BindCaller(func(string) memoryhost.Caller {
		return memoryEngineCaller(func(ctx context.Context, _ string, params, out any) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
			raw := `{"contract_version":2,"dataset_id":"sample","tagged":true,"has_more":false,"entries":[{"id":"beta","text":"beta gate","status":"active","project":"beta","visibility":"shared","source_ref":"project:beta"}]`
			if params.(memoryhost.EntriesV2).AllSharedProjects {
				raw += `,"all_shared_projects":true`
			}
			*out.(*json.RawMessage) = json.RawMessage(raw + "}")
			return nil
		})
	})
	shared := wire.MemoryEntriesParams{Query: "gate", AllSharedProjects: true}
	b := memoryTestBounds()
	b.CallTimeout = 2 * time.Second
	reads := h.PrimaryMemorySceneReads(ctx, b, shared, false)
	assertMemoryText(t, reads, "beta gate")
	if !reads[0].Pages[0].AllSharedProjects {
		t.Error("the byte trim lost the shared project acknowledgement")
	}

	delay = 300 * time.Millisecond
	if reads := h.PrimaryMemorySceneReads(ctx, b, shared, false); len(reads) != 1 || reads[0].Err == nil {
		t.Errorf("read ignored the engine's timeout: %+v", reads)
	}
	b.EngineTimeout = 3 * time.Second
	reads = h.PrimaryMemorySceneReads(ctx, b, shared, false)
	if len(reads) != 1 || reads[0].Err != nil {
		t.Fatalf("the engine's timeout cut the worker budget short: %+v", reads)
	}
	assertMemoryText(t, reads, "beta gate")
	// A longer engine timeout never extends the caller's own deadline.
	short, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	if reads := h.PrimaryMemorySceneReads(short, b, shared, false); len(reads) != 1 || reads[0].Err == nil {
		t.Errorf("read outlived its caller: %+v", reads)
	}
}
