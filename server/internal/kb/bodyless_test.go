package kb

import (
	"testing"
	"time"
)

func TestBodylessItemsFilterUsesMetadataAndMemo(t *testing.T) {
	st := metaCacheTestStore(t)
	for _, id := range []string{"one", "two", "hidden"} {
		it := metaCacheTestItem(KindDoc, id)
		it.Content = ""
		it.BodyHash = ""
		it.BodyState = ""
		it.BodyBytes = 0
		it.SensitiveCategories = nil
		it.URL = "https://example.com/" + id
		it.Source = "example"
		if id == "hidden" {
			it.SensitiveCategories = []string{"health"}
		}
		if err := st.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	st.itemFullReads.Store(0)
	e := &Engine{Store: st}
	hideCalls := 0
	hide := func(sensitive bool, category string) bool {
		hideCalls++
		return sensitive && category == "health"
	}
	got := e.BodylessItemsFiltered([]string{KindDoc}, "", 10, time.Time{}, hide)
	if len(got) != 2 {
		t.Fatalf("visible bodyless items = %d, want 2", len(got))
	}
	if reads := st.itemFullReads.Load(); reads != 0 {
		t.Fatalf("BodylessItemsFiltered made %d full Store.Item reads, want 0", reads)
	}
	if hideCalls != 3 {
		t.Fatalf("hide calls = %d, want one per candidate", hideCalls)
	}

	// Repeated evaluation of one request's kind/id reuses its memoized visibility decision.
	var memo VisibilityMemo
	calls := 0
	filter := bodylessFilter{hide: func(bool, string) bool {
		calls++
		return false
	}}
	it := &Item{Kind: KindDoc, ID: "one"}
	if !filter.allows(KindDoc, it, &memo) || !filter.allows(KindDoc, it, &memo) {
		t.Fatal("item unexpectedly hidden")
	}
	if calls != 1 || memo.Len() != 1 {
		t.Fatalf("memo hide calls = %d, entries = %d; want 1 and 1", calls, memo.Len())
	}
}
