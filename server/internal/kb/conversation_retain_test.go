package kb

import (
	"os"
	"testing"
)

func TestConversationProjectRestrictions(t *testing.T) {
	p := &Project{Slug: "work"}
	if !conversationProjectAllowed(p, "work") || conversationProjectAllowed(p, "other") {
		t.Fatal("binding")
	}
	for _, project := range []*Project{
		{Slug: "work", LocalOnly: true},
		{Slug: "work", Mode: referenceOnly},
		{Slug: "work", Status: "ignored"},
		{Slug: "work", Status: "merged"},
		{Slug: "work", SensitiveCategories: []string{"health"}},
	} {
		if conversationProjectAllowed(project, "work") {
			t.Fatal("restricted project")
		}
	}
}

func TestCurrentProjectEvidenceNamesOnlyAShareableSummary(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := &Project{Slug: "work", Name: "Work", Status: "active"}
	put := func(text string) {
		t.Helper()
		if err := st.PutProject(p); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.path(KindProject, "work", "summary.md"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("First version")
	digests, first := st.CurrentProjectEvidence("work")
	if len(digests) != 1 || first.Digest != digests[0] {
		t.Fatal(digests, first)
	}
	put("A second version")
	if digests, next := st.CurrentProjectEvidence("work"); len(digests) != 1 || next.Digest == first.Digest || next.SourceID != first.SourceID || next.SourceEpoch != first.SourceEpoch || next.Day != first.Day {
		t.Fatal("an edit changed the document of the summary")
	}
	put(" \n")
	if _, cleared := st.CurrentProjectEvidence("work"); cleared.Digest != "" {
		t.Fatal("a cleared summary keeps its last version")
	}
	p.LocalOnly = true
	put("A third version")
	if digests, hidden := st.CurrentProjectEvidence("work"); len(digests) != 0 || hidden.Digest != "" {
		t.Fatal("a local-only project has evidence")
	}
}
