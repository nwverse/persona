package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundscan"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/osproc"
)

var pendingTables = sceneuse.NewTables(map[string]sceneuse.Scene{"kb_write": sceneuse.SceneKBWrite},
	map[string]sceneuse.UsageRule{"deny": sceneuse.UsageDeny}, "*")

func writableTrack(_ context.Context, space string) sceneuse.InfoUse {
	return sceneuse.InfoUse{Known: space == "space-a", SourceTrack: space}
}

func failedInspection(ctx context.Context, cause error, rules ...assistantwire.TrackUsageRule) context.Context {
	return WithWriteInspect(ctx, func(text string) ([]string, error) {
		return sceneuse.EvaluateKBWrite(pendingTables, sceneuse.InfoUse{Rules: rules}, outboundscan.CredentialKinds(text), cause)
	})
}

func pendingFiles(t *testing.T, e *kb.Engine, count int) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(e.Store.Dir, pendingDir, "*"))
	if err != nil || len(paths) != count {
		t.Fatalf("private file count %d, want %d, err %v", len(paths), count, err)
	}
	return paths
}

func TestPendingWriteIsPrivateUntilClassified(t *testing.T) {
	for _, test := range []struct {
		name       string
		err        error
		categories []string
	}{
		{"deadline", context.DeadlineExceeded, []string{"finance"}},
		{"model error", errors.New("synthetic failure"), nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHost(t)
			ctx := failedInspection(relationToolContext(), test.err)
			const args = `{"kind":"projects","id":"sprout","log":"PrivateOrchid review"}`
			out, err := callKBUpdate(h, ctx, args)
			if err != nil || !strings.Contains(out, "categories: unknown") || strings.Contains(out, "PrivateOrchid") {
				t.Fatalf("receipt %q, %v", out, err)
			}
			path := pendingFiles(t, h.e, 1)[0]
			st, err := os.Stat(path)
			if err != nil || osproc.PosixFileMode && st.Mode().Perm() != 0600 {
				t.Fatalf("private mode: %v, %v", st, err)
			}
			raw, err := os.ReadFile(path)
			var p pendingWrite
			if err != nil || json.Unmarshal(raw, &p) != nil || p.Category != "unknown" || string(p.Args) != args || p.Space != "space-a" {
				t.Fatal("pending record lost its source, content or unknown classification")
			}
			// Reopen from disk. The worker has neither the request nor an in-memory queue.
			store, err := kb.NewStore(h.e.Store.Dir)
			if err != nil {
				t.Fatal(err)
			}
			h.e = &kb.Engine{Store: store}
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack, func(ctx context.Context, text, space string, _ time.Duration) ([]string, error) {
					if space != "space-a" || text != "PrivateOrchid review" {
						t.Error("wrong input to background classifier")
					}
					close(entered)
					select {
					case <-release:
						return test.categories, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}, time.Second)
			}()
			select {
			case <-entered:
			case <-done:
				t.Fatal("pending record was not retried")
			}
			h.outward = true
			if _, err := New(h).Tool(ctx, "kb_get", json.RawMessage(`{"kind":"projects","id":"sprout"}`)); !errors.Is(err, kb.ErrNotFound) {
				t.Errorf("outward read: %v", err)
			}
			for tool, args := range map[string]string{"kb_list": `{"kind":"projects"}`, "kb_search": `{"query":"PrivateOrchid"}`} {
				out, err := New(h).Tool(ctx, tool, json.RawMessage(args))
				if err != nil || strings.Contains(out, "sprout") || tool == "kb_search" && !strings.Contains(out, `"total_candidates":0`) {
					t.Errorf("pending entry visible to %s: %s, %v", tool, out, err)
				}
			}
			if hits := h.e.Find("PrivateOrchid", 10); len(hits) != 0 {
				t.Error("private bytes reached the search index")
			}
			close(release)
			<-done
			pendingFiles(t, h.e, 0)
			project, ok := store.Project("sprout")
			if !ok || !slices.Equal(project.SensitiveCategories, test.categories) || !strings.Contains(strings.Join(store.Log("sprout", 10), ""), "PrivateOrchid review") {
				t.Fatalf("incorrect project after promotion: %+v", project)
			}
			_, err = New(h).Tool(ctx, "kb_get", json.RawMessage(`{"kind":"projects","id":"sprout"}`))
			if len(test.categories) > 0 && !errors.Is(err, kb.ErrNotFound) || len(test.categories) == 0 && err != nil {
				t.Fatalf("post-classification read: %v", err)
			}
		})
	}
}

func TestPendingWriteHardDenials(t *testing.T) {
	h := newHost(t)
	deny := assistantwire.TrackUsageRule{Scene: "kb_write", Category: "*", Rule: "deny"}
	const note = `{"kind":"projects","id":"sprout","log":"Synthetic note"}`
	for _, tc := range []struct {
		ctx  context.Context
		args string
	}{
		{failedInspection(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true, Space: "health", NoKBWrite: true}), context.DeadlineExceeded, deny), note},
		{failedInspection(relationToolContext(), context.DeadlineExceeded, deny), note},
		{failedInspection(relationToolContext(), nil), note},
		{failedInspection(relationToolContext(), context.DeadlineExceeded), `{"kind":"projects","id":"sprout","log":"Synthetic note","op_id":"pass\u0077ord=synthetic_value"}`},
		{failedInspection(kbrel.WithCaller(t.Context(), kbrel.Caller{}), context.DeadlineExceeded), note},
		{failedInspection(relationToolContext(), context.DeadlineExceeded), `{"kind":"projects","id":"sprout","log":"api_key=` + "sk-" + `proj-synthetic0123456789abcdef"}`},
	} {
		if _, err := callKBUpdate(h, tc.ctx, tc.args); err == nil {
			t.Fatal("a hard denial was queued")
		}
	}
	pendingFiles(t, h.e, 0)
	if h.e.FindProject("sprout") != nil {
		t.Fatal("denied project was saved")
	}
}

func TestPendingRetryBackoffAndPolicyChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHost(t)
		ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
		if _, err := callKBUpdate(h, ctx, `{"kind":"projects","id":"leaf","log":"Synthetic review"}`); err != nil {
			t.Fatal(err)
		}
		calls := 0
		tag := func(context.Context, string, string, time.Duration) ([]string, error) {
			calls++
			return nil, errors.New("unavailable")
		}
		run := func() { RetryPendingWrites(ctx, h.e, pendingTables, writableTrack, tag, time.Second) }
		run()
		run()
		if calls != 1 {
			t.Fatal("retry ignored initial backoff")
		}
		<-time.After(time.Minute)
		run()
		<-time.After(time.Minute)
		run()
		if calls != 2 {
			t.Fatal("backoff did not double")
		}
		<-time.After(time.Minute)
		RetryPendingWrites(ctx, h.e, pendingTables, func(context.Context, string) sceneuse.InfoUse { return sceneuse.InfoUse{} }, tag, time.Second)
		run()
		if calls != 2 || h.e.FindProject("leaf") != nil {
			t.Fatal("revoked space reached model or storage")
		}
		if !strings.HasSuffix(pendingFiles(t, h.e, 1)[0], ".held") {
			t.Fatal("revoked write lost")
		}
	})
}

func TestPendingRelationsOnlyPublishGeneralMetadata(t *testing.T) {
	for _, cats := range [][]string{nil, {"relationships"}} {
		h := newHost(t)
		seedRelationToolEntities(t, h)
		ctx := failedInspection(relationToolContext(), errors.New("unavailable"))
		_, err := callKBRelations(h, ctx, `{"kind":"people","id":"alice","relations_add":[{"kind":"owns","to":"projects/atlas","basis":"Synthetic review"}]}`)
		if err != nil || len(h.e.Store.Relations()) != 0 {
			t.Fatalf("pending relation: %v", err)
		}
		pendingFiles(t, h.e, 1)
		RetryPendingWrites(ctx, h.e, pendingTables, writableTrack, func(context.Context, string, string, time.Duration) ([]string, error) { return cats, nil }, time.Second)
		edges := h.e.Store.Relations()
		if len(cats) > 0 {
			if len(edges) != 0 || !strings.HasSuffix(pendingFiles(t, h.e, 1)[0], ".held") {
				t.Fatal("sensitive edge was not isolated")
			}
			raw, err := os.ReadFile(pendingFiles(t, h.e, 1)[0])
			var held pendingWrite
			if err != nil || json.Unmarshal(raw, &held) != nil || held.Category != "relationships" {
				t.Fatal("confirmed relation category was lost")
			}
		} else if len(edges) != 1 || edges[0].Basis != "Synthetic review" || edges[0].Space != "space-a" {
			t.Fatal("general edge was not restored")
		}
	}
}

func TestPendingDoesNotReplaceNewerNote(t *testing.T) {
	h := newHost(t)
	ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
	if _, err := callKBUpdate(h, ctx, `{"kind":"projects","id":"leaf","note":"Earlier note"}`); err != nil {
		t.Fatal(err)
	}
	RetryPendingWrites(ctx, h.e, pendingTables, writableTrack, func(context.Context, string, string, time.Duration) ([]string, error) {
		if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"projects","id":"leaf","note":"Recent edit"}`); err != nil {
			t.Fatal(err)
		}
		return nil, nil
	}, time.Second)
	if project := h.e.FindProject("leaf"); project == nil || project.Note != "Recent edit" {
		t.Fatal("delayed write replaced newer content")
	}
	if !strings.HasSuffix(pendingFiles(t, h.e, 1)[0], ".held") {
		t.Fatal("conflicting write was lost")
	}
}

// The destination fingerprint is captured before classification starts, so an
// edit landing while the model call is still waiting is part of the conflict
// baseline rather than being absorbed into it.
func TestPendingFingerprintCapturedBeforeClassificationWait(t *testing.T) {
	for _, test := range []struct {
		name       string
		seed       func(t *testing.T, h *fakeHost)
		queued     string
		concurrent string
		assert     func(t *testing.T, h *fakeHost)
	}{
		{
			name:       "project note",
			seed:       func(t *testing.T, h *fakeHost) {},
			queued:     `{"kind":"projects","id":"leaf","note":"Queued note"}`,
			concurrent: `{"kind":"projects","id":"leaf","note":"Note written during the wait"}`,
			assert: func(t *testing.T, h *fakeHost) {
				p := h.e.FindProject("leaf")
				if p == nil || p.Note != "Note written during the wait" {
					t.Fatalf("newer note was overwritten or lost: %+v", p)
				}
			},
		},
		{
			name: "chat summary",
			seed: func(t *testing.T, h *fakeHost) {
				if err := h.e.Store.PutChat(&kb.Chat{ID: "synthetic-chat", Name: "Synthetic chat"}); err != nil {
					t.Fatal(err)
				}
				if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"chats","id":"synthetic-chat","summary":"Initial summary"}`); err != nil {
					t.Fatal(err)
				}
			},
			queued:     `{"kind":"chats","id":"synthetic-chat","summary":"Queued summary"}`,
			concurrent: `{"kind":"chats","id":"synthetic-chat","summary":"Summary written during the wait"}`,
			assert: func(t *testing.T, h *fakeHost) {
				body, err := os.ReadFile(filepath.Join(h.e.Store.Dir, "chats", "synthetic-chat", "summary.md"))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(body), "Summary written during the wait") || strings.Contains(string(body), "Queued summary") {
					t.Fatalf("newer summary was overwritten: %s", body)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHost(t)
			test.seed(t, h)
			ctx := WithWriteInspect(relationToolContext(), func(text string) ([]string, error) {
				// The foreground edit lands while classification is still in flight.
				if _, err := callKBUpdate(h, relationToolContext(), test.concurrent); err != nil {
					t.Error(err)
				}
				_, err := sceneuse.EvaluateKBWrite(pendingTables, sceneuse.InfoUse{},
					outboundscan.CredentialKinds(text), context.DeadlineExceeded)
				return nil, err
			})
			if _, err := callKBUpdate(h, ctx, test.queued); err != nil {
				t.Fatal(err)
			}
			RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack,
				func(context.Context, string, string, time.Duration) ([]string, error) { return nil, nil },
				time.Second)
			paths := pendingFiles(t, h.e, 1)
			if !strings.HasSuffix(paths[0], ".held") {
				t.Fatalf("edit during classification wait was not detected: %s", paths[0])
			}
			test.assert(t, h)
		})
	}
}

func TestPendingRelationsDoNotCrossEndpointReincarnation(t *testing.T) {
	h := newHost(t)
	seedRelationToolEntities(t, h)
	ctx := failedInspection(relationToolContext(), errors.New("unavailable"))
	if _, err := callKBRelations(h, ctx, `{"kind":"people","id":"alice","relations_add":[{"kind":"owns","to":"atlas","basis":"Queued basis"}]}`); err != nil {
		t.Fatal(err)
	}
	RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack,
		func(context.Context, string, string, time.Duration) ([]string, error) {
			if _, err := h.e.DeleteProject("atlas", time.Now()); err != nil {
				t.Error(err)
			}
			if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"projects","id":"atlas","note":"Recreated project"}`); err != nil {
				t.Error(err)
			}
			return nil, nil
		}, time.Second)
	paths := pendingFiles(t, h.e, 1)
	if !strings.HasSuffix(paths[0], ".held") {
		t.Fatalf("endpoint incarnation change did not hold the relation replay: %s", paths[0])
	}
	if edges := h.e.Store.Relations(); len(edges) != 0 {
		t.Fatalf("stale relation crossed the endpoint incarnation: %+v", edges)
	}
}

func TestPendingDoesNotResurrectProjectAfterTrashPrune(t *testing.T) {
	h := newHost(t)
	ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
	if _, err := callKBUpdate(h, ctx, `{"kind":"projects","id":"leaf","note":"Queued after permanent delete marker"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"projects","id":"leaf","note":"Created then deleted"}`); err != nil {
		t.Fatal(err)
	}
	trashEntry, err := h.e.DeleteProject("leaf", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	trashPath := filepath.Join(h.e.Store.Dir, ".trash", trashEntry.ID, "trash.json")
	raw, err := os.ReadFile(trashPath)
	if err != nil {
		t.Fatal(err)
	}
	var entry kb.TrashEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	entry.DeletedAt = time.Now().Add(-31 * 24 * time.Hour)
	aged, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trashPath, aged, 0o600); err != nil {
		t.Fatal(err)
	}
	if removed := h.e.Store.PruneTrash(time.Now(), 30); removed != 1 {
		t.Fatalf("pruned %d trash batches, want 1", removed)
	}
	RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack,
		func(context.Context, string, string, time.Duration) ([]string, error) { return nil, nil },
		time.Second)
	paths := pendingFiles(t, h.e, 1)
	if !strings.HasSuffix(paths[0], ".held") {
		t.Fatalf("pruned deletion did not isolate the pending write: %s", paths[0])
	}
	if h.e.FindProject("leaf") != nil {
		t.Fatal("pending replay resurrected a permanently pruned project")
	}
}

func TestPendingAllowsRecreateOfAlreadyTrashedSlug(t *testing.T) {
	h := newHost(t)
	if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"projects","id":"leaf","note":"Original note"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.DeleteProject("leaf", time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
	if _, err := callKBUpdate(h, ctx, `{"kind":"projects","id":"leaf","note":"Recreated via pending"}`); err != nil {
		t.Fatal(err)
	}
	RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack,
		func(context.Context, string, string, time.Duration) ([]string, error) { return nil, nil },
		time.Second)
	pendingFiles(t, h.e, 0)
	project := h.e.FindProject("leaf")
	if project == nil || project.Note != "Recreated via pending" {
		t.Fatalf("trashed slug was not recreated from the queued write: %+v", project)
	}
}

func TestPendingImplicitProjectSlugUsesDisplayName(t *testing.T) {
	h := newHost(t)
	ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
	if _, err := callKBUpdate(h, ctx, `{"kind":"projects","id":"My Project","note":"Queued slug marker"}`); err != nil {
		t.Fatal(err)
	}
	RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack,
		func(context.Context, string, string, time.Duration) ([]string, error) {
			if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"projects","id":"My Project","note":"Newer slug note"}`); err != nil {
				t.Error(err)
			}
			return nil, nil
		}, time.Second)
	paths := pendingFiles(t, h.e, 1)
	if !strings.HasSuffix(paths[0], ".held") {
		t.Fatalf("display-name slug mismatch did not hold the replay: %s", paths[0])
	}
	project := h.e.FindProject("my-project")
	if project == nil || project.Note != "Newer slug note" || strings.Contains(project.Note, "Queued slug marker") {
		t.Fatalf("stale replay reached the derived slug project: %+v", project)
	}
}

func TestPendingReceiptReportsUnsupportedFields(t *testing.T) {
	h := newHost(t)
	if err := h.e.Store.PutPerson(&kb.Person{ID: "alice", Name: "Alice"}); err != nil {
		t.Fatal(err)
	}
	ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
	out, err := callKBUpdate(h, ctx, `{"kind":"people","id":"alice","note":"Synthetic note","project_mode":"short"}`)
	if err != nil || !strings.Contains(out, "Not saved: project_mode") {
		t.Fatalf("unsupported field was not reported: %q, %v", out, err)
	}
	pendingFiles(t, h.e, 1)
}

func TestPendingRelationsDoNotOverwriteConcurrentEdit(t *testing.T) {
	h := newHost(t)
	seedRelationToolEntities(t, h)
	ctx := failedInspection(relationToolContext(), errors.New("unavailable"))
	if _, err := callKBRelations(h, ctx, `{"kind":"people","id":"alice","relations_add":[{"kind":"owns","to":"projects/atlas","basis":"Queued basis"}]}`); err != nil {
		t.Fatal(err)
	}
	RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack,
		func(context.Context, string, string, time.Duration) ([]string, error) {
			// A newer relation edit commits while classification is in flight.
			if _, err := callKBRelations(h, relationToolContext(), `{"kind":"people","id":"alice","relations_add":[{"kind":"owns","to":"projects/atlas","basis":"Newer basis"}]}`); err != nil {
				t.Error(err)
			}
			return nil, nil
		}, time.Second)
	paths := pendingFiles(t, h.e, 1)
	if !strings.HasSuffix(paths[0], ".held") {
		t.Fatalf("concurrent relation edit did not hold the queued replay: %s", paths[0])
	}
	edges := h.e.Store.Relations()
	if len(edges) != 1 || edges[0].Basis != "Newer basis" {
		t.Fatalf("stale relation replay overwrote newer edge: %+v", edges)
	}
}

// A queued create pinned while the project was absent must not resurrect it
// after a foreground create followed by soft deletion.
func TestPendingQueuedCreateDoesNotResurrectDeletedProject(t *testing.T) {
	h := newHost(t)
	ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
	if _, err := callKBUpdate(h, ctx, `{"kind":"projects","id":"leaf","note":"Queued note"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"projects","id":"leaf","note":"Foreground note"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.DeleteProject("leaf", time.Now()); err != nil {
		t.Fatal(err)
	}
	RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack,
		func(context.Context, string, string, time.Duration) ([]string, error) { return nil, nil },
		time.Second)
	paths := pendingFiles(t, h.e, 1)
	if !strings.HasSuffix(paths[0], ".held") {
		t.Fatalf("delete/recreate cycle did not hold the queued create: %s", paths[0])
	}
	if h.e.FindProject("leaf") != nil {
		t.Fatal("queued create resurrected the deleted project")
	}
}

// A summary-only chat edit rewrites summary.md without changing meta.json once
// the summary origin is set, and a profile-only person edit rewrites
// profiles.json and summary.md without changing meta.json. The delayed apply must
// notice either sidecar and never overwrite the newer whole-value content.
func TestPendingSidecarEditsInvalidateFingerprint(t *testing.T) {
	for _, test := range []struct {
		name       string
		seed       func(t *testing.T, h *fakeHost)
		queued     string
		recent     string
		sidecar    string
		wantRecent string
		wantOld    string
	}{
		{
			name: "chat summary",
			seed: func(t *testing.T, h *fakeHost) {
				if err := h.e.Store.PutChat(&kb.Chat{ID: "synthetic-chat", Name: "Synthetic chat"}); err != nil {
					t.Fatal(err)
				}
				if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"chats","id":"synthetic-chat","summary":"Initial summary"}`); err != nil {
					t.Fatal(err)
				}
			},
			queued:     `{"kind":"chats","id":"synthetic-chat","summary":"Queued older summary"}`,
			recent:     `{"kind":"chats","id":"synthetic-chat","summary":"Recent summary"}`,
			sidecar:    filepath.Join("chats", "synthetic-chat", "summary.md"),
			wantRecent: "Recent summary",
			wantOld:    "Queued older summary",
		},
		{
			name: "person profile",
			seed: func(t *testing.T, h *fakeHost) {
				if err := h.e.Store.PutPerson(&kb.Person{ID: "synthetic-person", Name: "Synthetic person"}); err != nil {
					t.Fatal(err)
				}
				if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"people","id":"synthetic-person","profile":{"facts":[{"text":"Initial fact","sources":["synthetic-source"]}]}}`); err != nil {
					t.Fatal(err)
				}
			},
			queued:     `{"kind":"people","id":"synthetic-person","profile":{"facts":[{"text":"Queued older fact","sources":["synthetic-source"]}]}}`,
			recent:     `{"kind":"people","id":"synthetic-person","profile":{"facts":[{"text":"Recent fact","sources":["synthetic-source"]}]}}`,
			sidecar:    filepath.Join("people", "synthetic-person", "profiles.json"),
			wantRecent: "Recent fact",
			wantOld:    "Queued older fact",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHost(t)
			test.seed(t, h)
			ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
			if _, err := callKBUpdate(h, ctx, test.queued); err != nil {
				t.Fatal(err)
			}
			metaPath := filepath.Join(h.e.Store.Dir, filepath.Dir(test.sidecar), "meta.json")
			before, err := os.ReadFile(metaPath)
			if err != nil {
				t.Fatal(err)
			}
			RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack,
				func(ctx context.Context, _, _ string, _ time.Duration) ([]string, error) {
					if _, err := callKBUpdate(h, relationToolContext(), test.recent); err != nil {
						t.Error(err)
					}
					return nil, nil
				}, time.Second)
			paths := pendingFiles(t, h.e, 1)
			if !strings.HasSuffix(paths[0], ".held") {
				t.Fatalf("sidecar edit did not hold the delayed write: %s", paths[0])
			}
			sidecarPath := filepath.Join(h.e.Store.Dir, test.sidecar)
			body, err := os.ReadFile(sidecarPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), test.wantRecent) || strings.Contains(string(body), test.wantOld) {
				t.Fatalf("newer sidecar content was overwritten: %s", body)
			}
			after, err := os.ReadFile(metaPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatal("foreground sidecar-only edit rewrote the primary metadata file")
			}
		})
	}
}
