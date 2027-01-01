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
			if err != nil || st.Mode().Perm() != 0600 {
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
