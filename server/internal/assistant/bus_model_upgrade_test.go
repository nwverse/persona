package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestManagerMigratesTriageAfterMergingConfigAndHello(t *testing.T) {
	for _, source := range []string{"manager file", "older hub models", "legacy config handoff", "global AI only"} {
		t.Run(source, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "manager.json")
			const defaults = `"ai":{"api":"responses","base_url":"https://models.example.invalid","api_key_file":"fixture-key","model":"global-model"},
				"kb":{"ai":{"model":"background-model"}}`
			const triage = `"inbox":{"triage_ai":{"model":"old-screening"}}`
			config := "{" + defaults + "}"
			var hello assistantwire.Hello
			switch source {
			case "manager file":
				config = "{" + defaults + "," + triage + "}"
			case "older hub models":
				hello.Models.TriageAI = &aiwire.Config{Model: "old-screening"}
			case "legacy config handoff":
				hello.LegacyConfig = json.RawMessage("{" + triage + "}")
			}
			if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				conn := bus.NewConn(r.Context(), ws)
				peer := rpc.New("test-hub", conn)
				peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
					if method == assistantwire.MethodHello {
						return hello, nil
					}
					return struct{}{}, nil
				}
				_ = peer.Serve(r.Context(), conn)
			}))
			defer srv.Close()
			st := &memStore{}
			run := func(check func(*Service, context.Context)) {
				b := NewBusHub(BusOptions{Hub: srv.URL, Token: "fixture-token", ConfigFile: file, Logf: testLogf(t)})
				s := New(Options{Hub: b, Store: func() Store { return st }, Logf: testLogf(t)})
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				done := make(chan error, 1)
				go func() { done <- b.Serve(ctx, s) }()
				defer func() {
					cancel()
					<-done
				}()
				if err := b.Wait(ctx); err != nil {
					t.Fatal(err)
				}
				check(s, ctx)
			}
			explicit := source != "global AI only"
			run(func(s *Service, ctx context.Context) {
				binding, err := s.models().ResolveModel(ctx, "inbox.triage")
				rec, readErr := s.models().ModelRecord(ctx, "inbox.triage")
				if err != nil || readErr != nil {
					t.Fatalf("read after hello: %v, %v", err, readErr)
				}
				if !explicit {
					if rec.Revision != 0 || rec.Binding != (ModelBinding{}) || binding.Provider != "legacy.kb" || binding.Model != "background-model" {
						t.Fatalf("global AI was treated as a separate selection: %+v, %+v", rec, binding)
					}
					return
				}
				cfg, err := s.models().ApiConfig(ctx, binding)
				if err != nil || rec.Revision != 1 || rec.Binding != (ModelBinding{Provider: "legacy.triage"}) || cfg.Model != "old-screening" {
					t.Fatalf("explicit legacy screening was lost at hello: %+v, model %q, %v", rec, cfg.Model, err)
				}
				res := modelRequest(s, http.MethodPatch, "inbox.triage", `{"revision":1,"provider":null,"model":null,"effort":null}`)
				if res.Code != http.StatusOK {
					t.Fatalf("follow KB: %d %s", res.Code, res.Body)
				}
			})
			run(func(s *Service, ctx context.Context) {
				rec, err := s.models().ModelRecord(ctx, "inbox.triage")
				wantRevision := int64(0)
				if explicit {
					wantRevision = 2
				}
				if err != nil || rec.Binding != (ModelBinding{}) || rec.Revision != wantRevision {
					t.Fatalf("screening override resurfaced after restart: %+v, %v", rec, err)
				}
				cfg, err := s.models().ResolveModel(ctx, "inbox.triage")
				if err != nil || cfg.Provider != "legacy.kb" || cfg.Model != "background-model" {
					t.Fatalf("after restart screening did not follow KB: %+v, %v", cfg, err)
				}
			})
		})
	}
}
