package kbtoolstest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
)

// CheckPendingProjects runs the background pass against the recovered test
// model and checks extension visibility on both sides of the transition.
func CheckPendingProjects(t *testing.T, k *knowledge.Component, tagger *infotag.Component, tables sceneuse.Tables, track func(context.Context, string) sceneuse.InfoUse) {
	t.Helper()
	ctx := t.Context()
	engine, err := k.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"beta", "delta"} {
		if engine.FindProject(id) != nil {
			t.Fatal("unclassified project published")
		}
		if _, ok, err := k.Request(ctx, "kb.get", json.RawMessage(`{"kind":"projects","id":"`+id+`"}`)); !ok || err == nil {
			t.Fatal("pending project reached an extension")
		}
	}
	if out, ok, err := k.Request(ctx, "kb.search", json.RawMessage(`{"query":"Untagged fallback"}`)); !ok || err != nil || strings.Contains(fmt.Sprint(out), "beta") {
		t.Fatal("pending project reached extension search")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		kbtools.RetryPendingWrites(ctx, engine, tables, track, tagger.RetryKBWrite, 3*time.Second)
	}()
	<-done
	for id, note := range map[string]string{"beta": "Untagged fallback write.", "delta": "Delayed tagging."} {
		p := engine.FindProject(id)
		if p == nil || !slices.Equal(p.SensitiveCategories, []string{"health"}) || !strings.Contains(strings.Join(engine.Store.Log(id, 10), ""), note) {
			t.Fatalf("project %s missing content or confirmed categories", id)
		}
		if _, ok, err := k.Request(ctx, "kb.get", json.RawMessage(`{"kind":"projects","id":"`+id+`"}`)); !ok || err == nil {
			t.Fatal("sensitive project reached an ungranted extension")
		}
	}
}
