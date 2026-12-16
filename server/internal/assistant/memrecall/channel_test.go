package memrecall

import (
	"slices"
	"strings"
	"testing"
)

func TestChannelIsolation(t *testing.T) {
	card := func(id string, tags ...string) RecallEntry { return makeRecallEntry(id, id, "world", tags, 620, 0) }
	a, b := "portrait:dim:guardrails:01234567", "portrait:dim:identity_stage:89abcdef"
	entries := []RecallEntry{card(a, "track:portrait"), card(b), card("general"), card("work", "track:work"), card("fact", "track:life"), card("noise", "scope:project:demo"), card("dual", "track:work", "track:portrait")}
	for _, tc := range []struct {
		q       Query
		project string
		want    []string
	}{
		{Query{channel: routeWork}, "", []string{"general", "work", "noise"}},
		{Query{personal: true}, "", []string{a, b, "fact", "general"}},
		{Query{tag: "生活"}, "", []string{"fact", a, b, "general"}}, // i18n-ignore
		{Query{channel: routePortrait}, "demo", []string{"noise", "general", "work"}},
	} {
		got := selectedRawIDs(tc.q.Select(false, entries, tc.project, "", nil, "", 3072, nil))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%+v: got %v want %v", tc, got, tc.want)
		}
	}
}

func TestExactSpaceAndRenderedBudget(t *testing.T) {
	short := "space:life"
	long := short + "-space"
	entries := []RecallEntry{
		makeRecallEntry("wrong", short, "world", []string{long}, 999, 0).WithOrigin("life-space"),
		makeRecallEntry("large", strings.Repeat("x", 750)+" (from: example source)", "world", []string{short}, 900, 1).WithMatchText("short"),
		makeRecallEntry("exact", strings.Repeat("x", 768), "world", []string{short}, 800, 2),
		makeRecallEntry("origin", "ok", "world", nil, 700, 3).WithOrigin("life"),
	}
	for _, budget := range []int{768, 770} {
		got := selectedRawIDs((Query{channel: routeLife, tag: short}).Select(true, entries, "", "", nil, "", budget, nil))
		want := []string{"exact"}
		if budget == 770 {
			want = append(want, "origin")
		}
		if !slices.Equal(got, want) {
			t.Errorf("budget %d: %v", budget, got)
		}
	}
	if hits, _, _ := ScoreEntry(short, "", []string{long}, nil, []string{short}); hits != 0 {
		t.Fatal("space prefix matched")
	}
}

func TestExplicitPersonalTerms(t *testing.T) {
	for _, term := range []string{"个人", "生活", "用户侧写", "personal", "life", "user profile", "profile", "個人", "プロフィール"} { // i18n-ignore
		if !IsDiscriminativeTerm(term) {
			t.Error(term)
		}
	}
	if !EntityStopwords["个人"] {
		t.Fatal("automatic stopword lost")
	} // i18n-ignore
}

func TestSpaceIntentUsesVisibleExactTracks(t *testing.T) {
	entries := []RecallEntry{makeRecallEntry("fact", "fact", "world", []string{"space:demo", "track:life"}, 620, 0)}
	if (Query{}).InSpace("demo", true, entries).route("", "") != routeLife {
		t.Fatal("missing life context")
	}
	if (Query{}).InSpace("dem", true, entries).route("", "") != routeAuto {
		t.Fatal("prefix selected a channel")
	}
	if (Query{}).InSpace("demo", true, entries).route("project", "") != routeWork {
		t.Fatal("project did not win")
	}
	if (Query{channel: routeAll}).InSpace("demo", true, entries).route("", "") != routeAll {
		t.Fatal("explicit channel lost")
	}
}
