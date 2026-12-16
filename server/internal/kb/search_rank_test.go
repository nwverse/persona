package kb

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSearchFieldDecay(t *testing.T) {
	e, dir := tierTestEngine(t)
	now := time.Now().UTC().Truncate(time.Second)
	e.SetClock(func() time.Time { return now })
	if searchDecay(now, now.Add(-30*24*time.Hour)) != .5 || searchDecay(now, now.Add(time.Hour)) != 1 {
		t.Fatal("invalid decay or future boost")
	}
	for _, it := range []Item{
		{ID: "a", Title: "First", Content: "needle", ModifiedAt: now},
		{ID: "b", Title: "Second", Summary: "needle", ModifiedAt: now},
		{ID: "c", Title: "needle", ModifiedAt: now},
		{ID: "d", Title: "needle old", ModifiedAt: now.Add(-90 * 24 * time.Hour)},
	} {
		it.Kind = KindDoc
		if err := e.Store.PutItem(&it); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"", KindDoc} {
		rep := e.searchTieredScoped("needle", kind, true, 4, nil)
		if len(rep.Hits) != 4 {
			t.Fatal(rep.Hits)
		}
		for i, id := range []string{"c", "b", "a", "d"} {
			if rep.Hits[i].Path != "docs/"+id+".json" {
				t.Fatal(rep.Hits)
			}
		}
		out, n, _, cut := e.SearchCoverageText("needle", kind, true, 1, nil)
		if n != 4 || !cut || !strings.Contains(out, "docs/c.json") {
			t.Fatal(out, n, cut)
		}
	}
	tierWrite(t, dir, "projects/plain/meta.json", `{"name":"unrelated","note":"compact"}`)
	tierWrite(t, dir, "projects/title/meta.json", `{"name":"compact"}`)
	if out := e.SearchKindText("compact", KindProject, false, 1, nil); !strings.HasPrefix(out, "projects/title/meta.json: ") {
		t.Fatal(out)
	}
}

func TestSearchDiversityBeyondCoverage(t *testing.T) {
	e, dir := tierTestEngine(t)
	const q = "orbits"
	for i := range 18 {
		tierWrite(t, dir, fmt.Sprintf("projects/p%02d/summary.md", i), tierRepeatLine("digest", q, 50))
		tierWrite(t, dir, fmt.Sprintf("projects/p%02d/meta.json", i), tierRepeatLine("entry", q, 50))
	}
	tierWrite(t, dir, "recordings/session/minutes.md", tierRepeatLine("minutes", q, 600))
	tierWrite(t, dir, "docs/z.json", `{"title":"orbits"}`)
	for i := range 4 {
		day := time.Now().UTC().AddDate(0, 0, -i).Format(time.DateOnly)
		tierWrite(t, dir, filepath.Join("chats", "busy", "messages", day+".md"), tierRepeatLine("chat", q, 600))
	}
	for _, limit := range []int{4, 20, 40} {
		out, n, _, cut := e.SearchCoverageText(q, "", true, limit, nil)
		if !cut || n != 500 || strings.Count(out, "\n") != limit {
			t.Fatal(n, cut, out)
		}
		for _, kind := range []string{KindDoc, KindRecording, KindProject, KindChat} {
			if !strings.Contains(out, "] "+kind+"/") {
				t.Fatalf("missing %s: %s", kind, out)
			}
		}
	}
	for _, kind := range []string{KindProject, KindChat} {
		out, n, _, cut := e.SearchCoverageText(q, kind, true, 40, nil)
		if !cut || n != 500 || strings.Contains(out, "[original]") || strings.Contains(out, "[derived]") {
			t.Fatal(n, cut, out)
		}
		if kind == KindChat && strings.Count(out, "busy/messages/") != 5 {
			t.Fatal(out)
		}
		for i := range 18 {
			if strings.Count(out, fmt.Sprintf("projects/p%02d/", i)) > 5 {
				t.Fatal(out)
			}
		}
	}
	if out, _, _, _ := e.SearchCoverageText(q, "", false, 20, func(rel string) bool { return strings.HasPrefix(rel, "docs/") }); strings.Contains(out, "chats/") || strings.Contains(out, "docs/") {
		t.Fatal(out)
	}
}

func TestSearchLateFieldWithinEntity(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "projects/notes/meta.json", tierRepeatLine("entry", "orbit", 600)+"  \"name\": \"orbit\"\n")
	out, n, _, cut := e.SearchCoverageText("orbit", KindProject, true, 1, nil)
	if !cut || n != 500 || !strings.Contains(out, `"name": "orbit"`) {
		t.Fatal(out, n, cut)
	}
}
