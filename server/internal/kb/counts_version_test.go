package kb

import (
	"testing"
	"time"
)

func TestStoreCountsVersionTracksCountAffectingMutations(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	assertBumped := func(label string, fn func()) {
		t.Helper()
		before := st.CountsVersion()
		fn()
		if after := st.CountsVersion(); after <= before {
			t.Fatalf("%s did not advance CountsVersion: before=%d after=%d", label, before, after)
		}
	}
	assertUnchanged := func(label string, fn func()) {
		t.Helper()
		before := st.CountsVersion()
		fn()
		if after := st.CountsVersion(); after != before {
			t.Fatalf("%s unexpectedly advanced CountsVersion: before=%d after=%d", label, before, after)
		}
	}

	// Creations across entity kinds advance CountsVersion.
	assertBumped("create project", func() {
		if err := st.PutProject(&Project{Slug: "alpha", Name: "Alpha"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("create chat", func() {
		if err := st.PutChat(&Chat{ID: "src-c1", Source: "src", SourceID: "c1", Kind: "group", Name: "Team"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("create person", func() {
		if err := st.PutPerson(&Person{ID: "src-u1", Source: "src", Name: "Alex"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("create titled doc", func() {
		if err := st.PutItem(&Item{Kind: KindDoc, Source: "src", ID: "d1", Title: "Design"}); err != nil {
			t.Fatal(err)
		}
	})
	recID := "11111111-1111-4111-8111-111111111111"
	assertBumped("create recording", func() {
		if _, err := e.PutRecording(recID, recUpload(1, now, true, "hello"), now); err != nil {
			t.Fatal(err)
		}
	})

	// Non-count-affecting updates on existing entities do not advance CountsVersion.
	assertUnchanged("update existing chat metadata", func() {
		if err := st.PutChat(&Chat{ID: "src-c1", Source: "src", SourceID: "c1", Kind: "group", Name: "Team Renamed"}); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("update project goal without status change", func() {
		if err := st.PutProject(&Project{Slug: "alpha", Name: "Alpha", Goal: "Ship cleanly"}); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("update project summary", func() {
		if err := st.PutSummary(KindProject, "alpha", "# Alpha\n\nSummary body.\n"); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("update person note without status change", func() {
		if err := st.PutPerson(&Person{ID: "src-u1", Source: "src", Name: "Alex", Note: "Updated note"}); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("update titled doc note keeping non-empty title", func() {
		if err := st.PutItem(&Item{Kind: KindDoc, Source: "src", ID: "d1", Title: "Design v2", Note: "Refined"}); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("put moment post", func() {
		if err := st.PutMomentPost(&MomentPost{ID: "m1", Source: "src", Author: "Alex", At: now, Text: "Update"}, nil); err != nil {
			t.Fatal(err)
		}
	})

	// Visibility/status flips and deletions advance CountsVersion.
	assertBumped("merge project status flip", func() {
		if err := st.PutProject(&Project{Slug: "alpha", Name: "Alpha", Status: "merged"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("ignore person status flip", func() {
		if err := st.PutPerson(&Person{ID: "src-u1", Source: "src", Name: "Alex", Status: "ignored"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("doc title emptied", func() {
		if err := st.PutItem(&Item{Kind: KindDoc, Source: "src", ID: "d1", Title: ""}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("delete recording", func() {
		if ok, err := e.DeleteRecording(recID, now.Add(time.Minute)); err != nil || !ok {
			t.Fatalf("DeleteRecording: ok=%v err=%v", ok, err)
		}
	})
	assertBumped("forget source", func() {
		if _, err := e.ForgetSource("src"); err != nil {
			t.Fatal(err)
		}
	})
}
