package proc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/extmgr/nodecallback"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The transport fixture runs only this test binary. OS profiles are
// exercised separately in extension/sandbox.
func wrapPreviewFixture(_ string, cmd string, args []string) (string, []string, []string, error) {
	return cmd, args, nil, nil
}

func TestPreviewPeerKeepsRestrictionAcrossIndependentCallbacks(t *testing.T) {
	base := host.Spec{ID: "example", Command: "example", RPC: true, Env: []string{"EXAMPLE_WRITE=1"},
		StartEnv: func() []string { panic("ordinary credentials requested") },
		Init:     func(context.Context) (extension.InitializeParams, error) { panic("ordinary init") },
		Handle: func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
			return connector.DryRunOnly(ctx), nil
		},
	}
	if _, err := previewSpec(base, "example", "scratch"); !errors.Is(err, connector.ErrPreviewSandboxUnavailable) {
		t.Fatalf("trusted process without preview sandbox: %v", err)
	}
	base.PreviewWrap = wrapPreviewFixture
	spec, err := previewSpec(base, "example", "scratch")
	if err != nil {
		t.Fatal(err)
	}
	init, err := spec.Init(t.Context())
	if err != nil || !spec.CleanEnv || spec.StartEnv != nil || spec.OnEvent != nil || slices.Contains(spec.Env, "EXAMPLE_WRITE=1") || init.Hub.Token != "" || init.Secrets != nil || init.Extension.DataDir != "scratch" {
		t.Fatal("shared authority in preview")
	}
	var wg sync.WaitGroup
	for range 20 {
		for _, isolated := range []bool{true, false} {
			wg.Go(func() {
				handler := base.Handle
				if isolated {
					handler = spec.Handle
				}
				got, _ := handler(context.Background(), "assistant.entries.write", json.RawMessage(`{"dry_run_enforced":false}`))
				if got != isolated {
					t.Error("caller forged preview state")
				}
			})
		}
	}
	wg.Wait()
	base.Attached = true
	if _, err := previewSpec(base, "example", "scratch"); err == nil {
		t.Fatal("attached peer shared")
	}
}

// The test binary speaks the extension protocol in a separate process. The
// guest supplies false in every reverse call and tries writes during both RPCs.
func TestPreviewTransportChild(t *testing.T) {
	if os.Getenv("PERSONA_PLUGIN_ID") != "preview-example" {
		return
	}
	var peer *pserve.Hub
	err := pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{
		ID: "preview-example", Version: "1.0.0",
		Init: func(ctx context.Context, p extension.InitializeParams, h *pserve.Hub) (map[string]any, error) {
			if p.Hub.Token != "" || os.Getenv("PERSONA_HUB_TOKEN") != "" {
				return nil, errors.New("credential in preview")
			}
			peer = h
			return nil, nil
		},
		Namespaces: map[string]pserve.Handler{"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			var args serve.DoParams
			if json.Unmarshal(params, &args) != nil || !args.DryRunEnforced || args.ConversationID != "origin" {
				return nil, errors.New("missing preview context")
			}
			for _, m := range []string{"assistant.entries.write", "assistant.entries.withdraw", "kb.update", "hub.call", "assistant.entries.list"} {
				var denied *rpc.Error
				err := peer.Call(ctx, m, map[string]bool{"dry_run_enforced": false}, nil)
				if !errors.As(err, &denied) || denied.Code != extension.CodePermissionDenied {
					return nil, fmt.Errorf("unexpected callback %s: %v", m, err)
				}
			}
			if method == "actions.describe" {
				return map[string]string{"summary": "safe"}, nil
			}
			return serve.CallResult{Text: "safe"}, nil
		}},
	})
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestPreviewTransportBlocksForgedWritesAndDoesNotGrantReads(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var checks atomic.Int32
	base := host.Start(ctx, host.Spec{ID: "preview-example", PreviewWrap: wrapPreviewFixture, Command: exe, Args: []string{"-test.run=^TestPreviewTransportChild$"}, RPC: true,
		Handle: func(ctx context.Context, m string, _ json.RawMessage) (any, error) {
			if err := nodecallback.CheckPreview(ctx, m); err != nil {
				return nil, err
			}
			if m != "assistant.entries.list" {
				t.Errorf("write reached callback: %s", m)
			}
			checks.Add(1)
			return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "read scope missing"}
		}})
	defer base.Stop()
	c := New(Config{ID: "example", Name: "Example", Link: &Link{Proc: base, ID: "example"}})
	ctx = connector.WithDryRunOnly(connector.WithCallContext(ctx, connector.CallContext{ConversationID: "origin"}))
	if _, summary, err := c.Describe(ctx, "example_update", json.RawMessage(`{}`)); err != nil || summary != "safe" {
		t.Fatalf("describe: %q %v", summary, err)
	}
	if text, err := c.Do(ctx, "example_update", json.RawMessage(`{}`)); err != nil || text != "safe" {
		t.Fatalf("do: %q %v", text, err)
	}
	if checks.Load() != 2 {
		t.Fatalf("ordinary read checks: %d", checks.Load())
	}
}
