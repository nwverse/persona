package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type webPublishSwitchHub struct {
	*fakeHub
	webpublishadapt.HubClient
	submitted   chan struct{}
	returnDraft chan struct{}
}

func (h *webPublishSwitchHub) ArtifactsConfig(context.Context) (assistantwire.ArtifactBusConfig, error) {
	return assistantwire.ArtifactBusConfig{Enabled: true, PublicOrigin: "https://pages.example.com"}, nil
}

func (h *webPublishSwitchHub) ArtifactsBlobsHas(_ context.Context, req assistantwire.ArtifactBlobsHasParams) (assistantwire.ArtifactBlobsHasResult, error) {
	return assistantwire.ArtifactBlobsHasResult{Present: req.Hashes}, nil
}

func (h *webPublishSwitchHub) ArtifactsDraftSubmit(ctx context.Context, _ assistantwire.ArtifactDraftSubmitParams) (assistantwire.ArtifactDraftSubmitResult, error) {
	close(h.submitted)
	select {
	case <-h.returnDraft:
		return assistantwire.ArtifactDraftSubmitResult{
			DraftID: "draft_fixture", Revision: 1, Status: assistantwire.ArtifactSubmitPendingConfirmation,
			PreviewURL: "https://pages.example.com/preview/", FileCount: 1,
		}, nil
	case <-ctx.Done():
		return assistantwire.ArtifactDraftSubmitResult{}, ctx.Err()
	}
}

func (h *webPublishSwitchHub) ArtifactsDraftBindCard(context.Context, assistantwire.ArtifactDraftBindCardParams) error {
	return nil
}

func TestHotWebPublishingSettlesTheOriginalCall(t *testing.T) {
	const moduleID = "web-publishing"
	mods := kernel.Builtin()
	i := slices.IndexFunc(mods, func(m modapi.Module) bool { return m.Info().ID == moduleID })
	if i < 0 {
		t.Skip("web publishing is excluded from this build")
	}
	for _, timing := range []string{"before the waiter", "after the waiter"} {
		t.Run(timing, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			const published = "https://pages.example.com/shared/"
			h := &webPublishSwitchHub{fakeHub: newFakeHub().withMachine(), submitted: make(chan struct{}), returnDraft: make(chan struct{})}
			st := &memStore{}
			s := withSettings(t, h.fakeHub, New(Options{
				Hub: h, Store: func() Store { return st }, Modules: mods[i : i+1], Logf: testLogf(t),
			}))
			h.setSessions("server", proto.Session{MachineID: "server", SessionID: "conversation", Assistant: true})
			s.originSet(ctx, "server", "conversation", OriginUser, "", "")
			port := s.moduleKernel(ctx).WebPublish()
			assertTools := func(want bool) {
				t.Helper()
				for _, name := range mods[i].Info().MCPTools {
					if _, ok := s.moduleToolIfAvailable(ctx, name); ok != want {
						t.Fatalf("tool %s available = %v, want %v", name, ok, want)
					}
					if !want {
						if _, _, handled := s.runModuleTool(ctx, "server", "conversation", name, nil); handled {
							t.Fatalf("disabled tool %s handled a new call", name)
						}
					}
				}
				if s.moduleKernel(ctx).WebPublish() != port {
					t.Fatal("switch replaced the manager's web publishing port")
				}
			}
			assertTools(true)
			type result struct {
				text    string
				err     error
				handled bool
			}
			reply := make(chan result, 1)
			go func() {
				text, err, handled := s.runModuleTool(ctx, "server", "conversation", modapi.WebPublishToolName,
					json.RawMessage(`{"title":"Example","html":"<p>Example</p>"}`))
				reply <- result{text, err, handled}
			}()
			finished := false
			t.Cleanup(func() {
				cancel()
				if !finished {
					<-reply
				}
			})
			select {
			case <-h.submitted:
			case res := <-reply:
				finished = true
				t.Fatalf("publish ended before the draft: %+v", res)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			waitForCard := func() proto.Interaction {
				t.Helper()
				var questions []proto.Interaction
				waitForCondition(t, 5*time.Second, "publication confirmation", func() bool {
					questions = s.pendingQuestions()
					return len(questions) == 1
				})
				return questions[0]
			}
			ev := assistantwire.ArtifactDraftSettledEvent{
				DraftID: "draft_fixture", ArtifactID: "page_fixture", Status: assistantwire.ArtifactDraftPublished, URL: published, Version: 1,
			}
			early := timing == "before the waiter"
			if !early {
				close(h.returnDraft)
				ev.InteractionID = wireids.InteractionID(waitForCard().ID)
			}
			switchTestModule(t, s, moduleID, false)
			assertTools(false)
			raw, err := json.Marshal(ev)
			mustDo(t, err)
			if !s.FleetEvent(ctx, assistantwire.EventArtifactDraftSettled, raw) {
				t.Fatal("hub settlement was not handled")
			}
			if early {
				switchTestModule(t, s, moduleID, true)
				close(h.returnDraft)
				// The settlement arrived before the card existed. The local card can now be dismissed.
				_, err := s.Action(ctx, Action{Op: "answer", InteractionID: waitForCard().ID, Answer: json.RawMessage(`{"dismiss":true}`)})
				mustDo(t, err)
			}
			select {
			case res := <-reply:
				finished = true
				var out modapi.WebPublishResult
				if res.err != nil || !res.handled || json.Unmarshal([]byte(res.text), &out) != nil ||
					out.Status != modapi.WebPublishOutcomePublished || out.URL != published {
					t.Fatalf("original publish = %+v", res)
				}
			case <-ctx.Done():
				t.Fatal("the original publishing waiter did not finish")
			}
			switchTestModule(t, s, moduleID, true)
			assertTools(true)
		})
	}
}
