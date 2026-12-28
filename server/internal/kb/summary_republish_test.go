package kb

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func republishEngine(t *testing.T) *Engine {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.RecordSourceEvents = func() bool { return true }
	return &Engine{Store: st}
}

func putRepublishProject(t *testing.T, e *Engine, slug string, mutate func(*Project)) {
	t.Helper()
	p := &Project{Slug: slug, Name: slug, Status: "active"}
	if mutate != nil {
		mutate(p)
	}
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	// Reference-only projects reject the summary writer, so seed the file directly.
	dir := filepath.Join(e.Store.Dir, KindProject, slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.md"),
		[]byte("Engineering summary stays byte-identical.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRepublishProjectSummaryReusesCurrentBytesAndIsIdempotent(t *testing.T) {
	e := republishEngine(t)
	putRepublishProject(t, e, "atlas", nil)

	slug, err := e.ApplyUserWithRetain(KindProject, "atlas", UserUpdate{RepublishSummary: true})
	if err != nil || slug != "atlas" {
		t.Fatalf("first republish: slug=%q err=%v", slug, err)
	}
	events, err := e.Store.SourceEventReceipts(0, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("want one receipt, got %d err=%v", len(events), err)
	}
	if got := string(events[0].SourceRefs[0].SourceID); got != "project:atlas" {
		t.Fatalf("source id = %q", got)
	}

	// The same file revision has the same EventID: a retry must not append a second receipt.
	if _, err := e.ApplyUserWithRetain(KindProject, "atlas", UserUpdate{RepublishSummary: true}); err != nil {
		t.Fatal(err)
	}
	events, _ = e.Store.SourceEventReceipts(0, 10)
	if len(events) != 1 {
		t.Fatalf("idempotent republish appended %d receipts", len(events))
	}

	// No summary lock and no content change.
	p, ok, err := e.Store.ProjectStrict("atlas")
	if err != nil || !ok {
		t.Fatal(err)
	}
	for _, f := range p.LockedFields {
		if f == "summary" {
			t.Fatal("republish locked the summary field")
		}
	}
	if got := e.Store.Summary(KindProject, "atlas"); got != "Engineering summary stays byte-identical.\n" {
		t.Fatalf("summary changed: %q", got)
	}
}

func TestRepublishProjectSummaryRequiresOwnerPath(t *testing.T) {
	e := republishEngine(t)
	putRepublishProject(t, e, "atlas", nil)

	// The HTTP/extension entry is ApplyUser (retain=false); it must not publish a receipt.
	if _, err := e.ApplyUser(KindProject, "atlas", UserUpdate{RepublishSummary: true}); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("ApplyUser err = %v, want ErrNotOwner", err)
	}
	if _, err := e.ApplyUserWithRetain(KindProject, "atlas", UserUpdate{
		RepublishSummary: true, NotOwner: true,
	}); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("NotOwner err = %v, want ErrNotOwner", err)
	}
	if _, head, err := e.Store.SourceEventHead(); err != nil || head != 0 {
		t.Fatalf("rejected calls must not publish: head=%d err=%v", head, err)
	}
}

func TestRepublishProjectSummarySkipsIneligibleProjects(t *testing.T) {
	cases := map[string]func(*Project){
		"merged":         func(p *Project) { p.Status = "merged"; p.MergedInto = "other" },
		"ignored":        func(p *Project) { p.Status = "ignored" },
		"reference-only": func(p *Project) { p.Mode = referenceOnly },
		"local-only":     func(p *Project) { p.LocalOnly = true },
		"classified":     func(p *Project) { p.SensitiveCategories = []string{"finance"} },
	}
	for slug, mutate := range cases {
		t.Run(slug, func(t *testing.T) {
			e := republishEngine(t)
			putRepublishProject(t, e, slug, mutate)
			_, err := e.ApplyUserWithRetain(KindProject, slug, UserUpdate{RepublishSummary: true})
			if !errors.Is(err, ErrInvalidProjectSource) {
				t.Fatalf("err = %v, want ErrInvalidProjectSource", err)
			}
			if _, head, _ := e.Store.SourceEventHead(); head != 0 {
				t.Fatalf("ineligible project published receipt at %d", head)
			}
		})
	}
}

func TestRepublishProjectSummaryRejectsNonProjectKind(t *testing.T) {
	e := republishEngine(t)
	_, err := e.ApplyUserWithRetain(KindChat, "thread", UserUpdate{RepublishSummary: true})
	if err == nil || err.Error() != "republish_summary applies to projects" {
		t.Fatalf("err = %v", err)
	}
}
