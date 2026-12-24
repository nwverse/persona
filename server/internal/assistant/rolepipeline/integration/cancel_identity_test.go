package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func cancelBody(key string) string {
	raw, _ := json.Marshal(map[string]string{"idempotency_key": key})
	return string(raw)
}

func TestPipelineCancelExactKeysAcrossAliasesAndReopen(t *testing.T) {
	hub := &roleTestHub{}
	svc, _, st := newReviewService(t, hub)
	for _, alias := range []string{"todos", "tasks"} {
		other := "tasks"
		if alias == "tasks" {
			other = "todos"
		}
		for _, tc := range []struct{ name, first, next string }{
			{"spaces", "review  task", "review task"},
			{"line break", "review\ntask", "review task"},
			{"shared prefix", strings.Repeat("p", 4095) + "A", strings.Repeat("p", 4095) + "B"},
		} {
			t.Run(alias+"/"+tc.name, func(t *testing.T) {
				id := createReviewTodo(t, svc, "Cancel the review")
				st.seedPipeline(t, id, blockedPipeline(t, id, time.Now().UTC()))
				path := alias + "/" + id + "/pipeline/cancel"
				alt := other + "/" + id + "/pipeline/cancel"
				first := pipelineResult(t, pipelineRequest(svc, path, "full", "en", cancelBody(tc.first)))
				if first.Replayed || first.Pipeline.State != assistantwire.RolePipelineCancelled || first.Pipeline.CancelKey != tc.first {
					t.Fatalf("cancel key was changed: %q", first.Pipeline.CancelKey)
				}
				writes := st.pipelineWrites(id)
				dup := pipelineResult(t, pipelineRequest(svc, alt, "full", "en", cancelBody(tc.first)))
				different := pipelineRequest(svc, alt, "full", "en", cancelBody(tc.next))
				if !dup.Replayed || different.Code != http.StatusConflict || st.pipelineWrites(id) != writes {
					t.Fatalf("wrong key match on cancelled pipeline: replayed=%v other=%d", dup.Replayed, different.Code)
				}
				for _, patch := range []string{`{"done":true}`, `{"done":false}`} {
					if rec := pipelineWrite(t, svc, http.MethodPatch, "/api/v1/todos/"+id, patch); rec.Code != http.StatusOK {
						t.Fatalf("PATCH %s: %d %s", patch, rec.Code, rec.Body.String())
					}
				}
				writes = st.pipelineWrites(id)
				old := pipelineResult(t, pipelineRequest(svc, alt, "full", "en", cancelBody(tc.first)))
				if !old.Replayed || old.Pipeline.State != assistantwire.RolePipelineRunning || old.Pipeline.CancelKey != "" ||
					!old.Pipeline.CancelReceipts[tc.first] || old.Pipeline.CancelReceipts[tc.next] || st.pipelineWrites(id) != writes {
					t.Fatalf("an old cancel closed a reopened task: state=%s replayed=%v", old.Pipeline.State, old.Replayed)
				}
				next := pipelineResult(t, pipelineRequest(svc, path, "full", "en", cancelBody(tc.next)))
				if next.Replayed || next.Pipeline.State != assistantwire.RolePipelineCancelled || next.Pipeline.CancelKey != tc.next || st.pipelineWrites(id) != writes+1 {
					t.Fatalf("distinct cancel was lost: state=%s replayed=%v", next.Pipeline.State, next.Replayed)
				}
			})
		}
	}
}

func TestPipelineCancelInvalidKeysHaveNoEffects(t *testing.T) {
	hub := &roleTestHub{}
	svc, _, st := newReviewService(t, hub)
	id := createReviewTodo(t, svc, "Reject invalid cancel keys")
	st.seedPipeline(t, id, blockedPipeline(t, id, time.Now().UTC()))
	before := string(st.pipelineRaw(id))
	for _, alias := range []string{"todos", "tasks"} {
		path := alias + "/" + id + "/pipeline/cancel"
		for _, body := range []string{cancelBody("key\x00suffix"), cancelBody(strings.Repeat("é", 2049)), `{"idempotency_key":"\ud800"}`, `{"idempotency_key":null}`} {
			if rec := pipelineRequest(svc, path, "full", "en", body); rec.Code != http.StatusBadRequest {
				t.Fatalf("%s invalid key returned %d", alias, rec.Code)
			}
		}
		for _, role := range []string{"answer", "readonly"} {
			if rec := pipelineRequest(svc, path, role, "en", cancelBody("valid")); rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s returned %d", alias, role, rec.Code)
			}
		}
	}
	if st.pipelineWrites(id) != 0 || before != string(st.pipelineRaw(id)) || len(hub.sent()) != 0 {
		t.Fatal("invalid or unauthorized cancellation had side effects")
	}
}

func TestPipelineCancelConflictNeverClosesANewRound(t *testing.T) {
	hub := &roleTestHub{}
	svc, _, st := newReviewService(t, hub)
	for _, alias := range []string{"todos", "tasks"} {
		for _, change := range []string{"replacement", "round", "generation", "reopened", "same cancel", "same key reopened"} {
			t.Run(alias+"/"+change, func(t *testing.T) {
				now := time.Now().UTC()
				id := createReviewTodo(t, svc, "Keep the current task open")
				p := blockedPipeline(t, id, now)
				p.State = assistantwire.RolePipelineRunning
				st.seedPipeline(t, id, p)
				const key = "first  request"
				st.conflictNextPutWith(id, func(cur *assistantwire.RolePipeline) {
					switch change {
					case "replacement":
						cur.CreatedAt = cur.CreatedAt.Add(time.Second)
					case "round":
						cur.ReworkRounds++
					case "generation":
						cur.Stages[cur.Current].VerifyGeneration++
					default:
						rolepipeline.SyncTaskReviewDetailed(cur, rolepipeline.TaskReviewClosed, "", now.Add(time.Second))
						if change != "reopened" {
							cur.CancelKey = key
						}
						if change != "same cancel" {
							rolepipeline.SyncTaskReviewDetailed(cur, rolepipeline.TaskReviewReopened, "", now.Add(2*time.Second))
						}
					}
				})
				rec := pipelineRequest(svc, alias+"/"+id+"/pipeline/cancel", "full", "en", cancelBody(key))
				if change == "same cancel" || change == "same key reopened" {
					if replay := pipelineResult(t, rec); !replay.Replayed {
						t.Fatal("lost exact replay")
					}
				} else if rec.Code != http.StatusConflict {
					t.Fatalf("stale cancellation returned %d: %s", rec.Code, rec.Body.String())
				}
				got := st.pipelineDocument(t, id)
				if st.pipelineWrites(id) != 1 || change != "same cancel" && got.State != assistantwire.RolePipelineRunning || len(hub.sent()) != 0 {
					t.Fatalf("late cancellation crossed the original revision: writes=%d state=%s", st.pipelineWrites(id), got.State)
				}
			})
		}
	}
}
