package memorydream

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLeaderProgressKeyIsScopedPerSession(t *testing.T) {
	if got := LeaderProgressKey("leader-a"); got != ProgressKey+".leader.leader-a" {
		t.Fatalf("leader key = %q", got)
	}
	if LeaderProgressKey("a") == LeaderProgressKey("b") || LeaderProgressKey("a") == ProgressKey {
		t.Fatal("leader watermark keys must be distinct from each other and from the main key")
	}
}

func TestPreferencesUsesPerScopeProgressKey(t *testing.T) {
	store := make(preferencesTestStore)
	mainBefore := Progress{Machine: "server", Session: "main", Seq: 1, CheckedAt: time.Now().Add(-48 * time.Hour)}
	leaderBefore := Progress{Machine: "server", Session: "leader-1", Seq: 2, CheckedAt: time.Now().Add(-48 * time.Hour)}
	if err := store.PutSetting(t.Context(), ProgressKey, mainBefore); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), LeaderProgressKey("leader-1"), leaderBefore); err != nil {
		t.Fatal(err)
	}
	h := &preferencesTestHost{page: Page{Items: []proto.Item{
		{Seq: 3, Role: "user", Kind: proto.KindText, Text: "Leader correction"},
	}}}
	p := PreferencesOn(store, h).WithProgressKey(LeaderProgressKey("leader-1"))
	p.Run(t.Context(), "server", "leader-1", "/home/example", "default")

	var mainGot Progress
	if ok, err := store.Setting(t.Context(), ProgressKey, &mainGot); err != nil || !ok {
		t.Fatalf("read main progress: ok=%v err=%v", ok, err)
	}
	if mainGot.Seq != 1 || mainGot.Session != "main" {
		t.Fatalf("main checkpoint must be untouched by a leader pass: %+v", mainGot)
	}
	var leaderGot Progress
	if ok, err := store.Setting(t.Context(), LeaderProgressKey("leader-1"), &leaderGot); err != nil || !ok {
		t.Fatalf("read leader progress: ok=%v err=%v", ok, err)
	}
	if leaderGot.Seq != 3 || leaderGot.Session != "leader-1" {
		t.Fatalf("leader checkpoint = %+v, want seq 3 session leader-1", leaderGot)
	}
	if h.generated != 1 {
		t.Fatalf("leader pass should call the model once, got %d", h.generated)
	}
}

func TestSelectDreamLeadersFiltersAndCaps(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	busy := map[string]bool{"busy": true}
	isBusy := func(s string) bool { return busy[s] }
	in := []DreamLeaderTarget{
		{Machine: "mac", Session: "online-a", Online: true},
		{Machine: "mac", Session: "online-b", Online: true},
		{Machine: "mac", Session: "online-c", Online: true}, // capped
		{Machine: "mac", Session: "main", Online: true},     // excluded: main
		{Machine: "mac", Session: "offline", Online: false}, // excluded
		{Machine: "other", Session: "remote", Online: true}, // excluded: different machine
		{Machine: "mac", Session: "busy", Online: true},     // excluded: busy
		{Machine: "", Session: "no-machine", Online: true},  // excluded
	}
	got := selectDreamLeaders(in, "main", "mac", same, isBusy)
	if len(got) != maxLeaderDreamPasses {
		t.Fatalf("selected %d leaders, want cap %d: %+v", len(got), maxLeaderDreamPasses, got)
	}
	if got[0].Session != "online-a" || got[1].Session != "online-b" {
		t.Fatalf("unexpected selection order: %+v", got)
	}
}

func TestCheckpointKeyForRunScopesLeaderRecovery(t *testing.T) {
	main := "main-chat"
	mainRun := Run{Change: &Change{Progress: &Progress{Session: main}}}
	if got := checkpointKeyForRun(mainRun, main); got != ProgressKey {
		t.Fatalf("main run key = %q, want %q", got, ProgressKey)
	}
	leaderRun := Run{Change: &Change{Progress: &Progress{Session: "leader-9"}}}
	if got := checkpointKeyForRun(leaderRun, main); got != LeaderProgressKey("leader-9") {
		t.Fatalf("leader run key = %q", got)
	}
	noProgress := Run{}
	if got := checkpointKeyForRun(noProgress, main); got != ProgressKey {
		t.Fatalf("run without progress key = %q, want %q", got, ProgressKey)
	}
}

func TestBindingLeaderSwitchDefaultsOff(t *testing.T) {
	var b Binding
	if b.dreamingLeaders {
		t.Fatal("zero binding must not dream leaders")
	}
	leaders := []DreamLeaderTarget{{Machine: "m", Session: "lead", Online: true}}
	on := NewBinding("m", "main", true, func(context.Context) string { return "m" }).WithLeaderDreaming(true, leaders)
	if !on.dreamingLeaders || !on.dreaming || len(on.leaders) != 1 {
		t.Fatalf("leader binding = %+v", on)
	}
	off := on.WithLeaderDreaming(false, nil)
	if off.dreamingLeaders || len(off.leaders) != 0 {
		t.Fatal("WithLeaderDreaming(false) must turn the flag off and clear leaders")
	}
}
