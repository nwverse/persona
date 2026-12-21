package memorydream

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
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

func TestLeadersSwitchDefaultsOff(t *testing.T) {
	ctx := context.Background()
	if leadersEnabled(ctx, nil) {
		t.Fatal("nil store must default the leader switch off")
	}
	store := make(preferencesTestStore)
	if leadersEnabled(ctx, store) {
		t.Fatal("missing key must default off")
	}
	if err := store.PutSetting(ctx, LeadersSwitchKey, true); err != nil {
		t.Fatal(err)
	}
	if !leadersEnabled(ctx, store) {
		t.Fatal("explicit true must enable the switch")
	}
}

// TestLeaderTargetsFromSeatsMatchesRootFiltering is the parity/negative-case check the task requires: the component
// mapping must admit exactly the direction seats the root used to admit and reject every seat that the shared
// supervised directory / scope rules exclude (main chat, space supervisor, outside direction, empty id). The safety
// filtering itself stays inside supervisionstore (the root constructs one Directory with its restricted closure);
// here we assert the scope mapping on the records that directory returns.
func TestLeaderTargetsFromSeatsMatchesRootFiltering(t *testing.T) {
	seats := []supervisionstore.Record{
		{ID: "dir-a", Scope: "direction", MachineID: "mac"},
		{ID: "dir-b", Scope: "direction", MachineID: "mac"},
		{ID: "main", Scope: "direction", MachineID: "mac"},                                      // excluded: main chat
		{ID: "space-1", Scope: "space", MachineID: "mac"},                                       // excluded: space supervisor
		{ID: "outside-1", Scope: "direction", MachineID: "mac", Outside: json.RawMessage(`{}`)}, // excluded: outside
		{ID: "", Scope: "direction", MachineID: "mac"},                                          // excluded: empty id
		{ID: "dir-c", Scope: "direction"},                                                       // host falls back to assistant machine
	}
	got := LeaderTargetsFromSeats(seats, "main", "mac")
	if len(got) != 3 {
		t.Fatalf("targets = %+v, want dir-a/dir-b/dir-c only", got)
	}
	want := map[string]string{"dir-a": "mac", "dir-b": "mac", "dir-c": "mac"}
	for _, target := range got {
		if want[target.Session] != target.Machine {
			t.Fatalf("target %+v has unexpected machine", target)
		}
	}
}
