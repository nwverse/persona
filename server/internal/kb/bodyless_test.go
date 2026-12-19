package kb

import "testing"

func TestBodylessItemsFilterUsesMetadataAndMemo(t *testing.T) {
	st := metaCacheTestStore(t)
	for _, id := range []string{"one", "two", "hidden"} {
		it := metaCacheTestItem(KindDoc, id)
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
	filter := BodylessFilter{Hide: func(sensitive bool, category string) bool {
		hideCalls++
		return sensitive && category == "health"
	}}
	got := e.BodylessItemsFiltered([]string{KindDoc}, "", 10, filter)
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
	memoFilter := BodylessFilter{Hide: func(bool, string) bool {
		calls++
		return false
	}}
	it := &Item{Kind: KindDoc, ID: "one"}
	if !memoFilter.allows(KindDoc, it, &memo) || !memoFilter.allows(KindDoc, it, &memo) {
		t.Fatal("item unexpectedly hidden")
	}
	if calls != 1 || memo.Len() != 1 {
		t.Fatalf("memo hide calls = %d, entries = %d; want 1 and 1", calls, memo.Len())
	}
}
