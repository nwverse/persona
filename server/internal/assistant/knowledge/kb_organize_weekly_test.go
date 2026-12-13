package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http/httptest"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The organize lane's weekly tidy (kb_organize_weekly*.go) against a fake hub, a real knowledge base on disk and a fake
// computer behind host.Call: its launchers, its home where the round's directory is made, the files written and read
// there, the session the round starts and what that session says. No real model, no hub, no computer. Every topic,
// subtopic, point, computer and person below is a placeholder.

const weeklyHome = "/home/sam"

// weeklyCall is one call the computer got.
type weeklyCall struct {
	method string
	params map[string]any
}

// weeklyComputer is the computer the settings name ("studio").
type weeklyComputer struct {
	mu        sync.Mutex
	f         *fakeHub
	launchers []map[string]any
	dirs      map[string]bool
	files     map[string]string
	revision  int
	calls     []weeklyCall
	refuse    []error // the starts' answers in turn: a refusal, or nil to start
	chunk     int     // the most a file.chunk read answers (0: what it asks)
	changeAt  int     // the file.chunk read (counting from 1) that finds the file changed; 0: none
	chunks    int
	items     []proto.Item      // the session's last turn
	full      map[string]string // an item's whole text, by id
}

func newWeeklyComputer(f *fakeHub) *weeklyComputer {
	return &weeklyComputer{f: f, dirs: map[string]bool{weeklyHome: true}, files: map[string]string{}, full: map[string]string{},
		launchers: []map[string]any{{"name": "claude", "agent_type": "claude"}, {"name": "codex", "agent_type": "codex"},
			{"name": "claude-desktop", "source": "claude_desktop", "agent_type": "claude"}}}
}

func (pc *weeklyComputer) handle(_ context.Context, target, method string, params any) (any, error) {
	raw, _ := json.Marshal(params)
	var p map[string]any
	_ = json.Unmarshal(raw, &p)
	pc.mu.Lock()
	defer pc.mu.Unlock()
	pc.calls = append(pc.calls, weeklyCall{method, p})
	if target != "studio" {
		return nil, assistantwire.ErrNoDevice
	}
	str := func(k string) string { s, _ := p[k].(string); return s }
	num := func(k string) int { n, _ := p[k].(float64); return int(n) }
	switch method {
	case assistantwire.DeviceLaunchersList:
		return map[string]any{"launchers": pc.launchers}, nil
	case organizeFileMkdir:
		dir := str("dir") + "/" + str("name")
		switch {
		case !pc.dirs[str("dir")]:
			return nil, &rpc.Error{Code: "not_found", Message: "no such directory"}
		case pc.dirs[dir]:
			return nil, &rpc.Error{Code: proto.CodeExists, Message: str("name") + " already exists"}
		}
		pc.dirs[dir] = true
		return map[string]any{"path": dir}, nil
	case organizeFileWrite:
		file := str("path")
		_, taken := pc.files[file]
		switch {
		case !pc.dirs[path.Dir(file)]:
			return nil, &rpc.Error{Code: "not_found", Message: "no such directory"}
		case taken && p["create"] == true:
			return nil, &rpc.Error{Code: proto.CodeExists, Message: "taken"}
		case len(str("text")) > 4<<20:
			return nil, &rpc.Error{Code: proto.CodeTooLarge, Message: "too large"}
		}
		pc.files[file] = str("text")
		pc.revision++
		return map[string]any{"path": file}, nil
	case organizeFileChunk:
		file := str("path")
		text, ok := pc.files[file]
		if !ok {
			return nil, &rpc.Error{Code: "not_found", Message: "no such file"}
		}
		rev := fmt.Sprint("r", pc.revision)
		if num("length") == 0 {
			return proto.FileChunk{Path: file, Size: int64(len(text)), Revision: rev}, nil
		}
		pc.chunks++
		if pc.changeAt == pc.chunks || str("revision") != rev {
			return nil, &rpc.Error{Code: proto.CodeFileChanged, Message: "file changed during download"}
		}
		n := num("length")
		if pc.chunk > 0 {
			n = min(n, pc.chunk)
		}
		off := num("offset")
		n = min(n, len(text)-off)
		return proto.FileChunk{Path: file, Size: int64(len(text)), Revision: rev, Offset: int64(off), Data: []byte(text[off : off+n])}, nil
	case assistantwire.DeviceSessionStart:
		n := 0
		for _, c := range pc.calls[:len(pc.calls)-1] {
			if c.method == assistantwire.DeviceSessionStart {
				n++
			}
		}
		if n < len(pc.refuse) && pc.refuse[n] != nil {
			return nil, pc.refuse[n]
		}
		row := proto.Session{MachineID: "studio", SessionID: str("session_id"), Starting: true, Status: proto.StatusIdle, Cwd: str("cwd")}
		pc.f.SetSessions("studio", row)
		return map[string]any{"session": row}, nil
	case assistantwire.DeviceSessionItems:
		return map[string]any{"items": pc.items}, nil
	case organizeSessionItem:
		return proto.Item{ID: str("item_id"), Role: "assistant", Kind: proto.KindText, Text: pc.full[str("item_id")]}, nil
	case organizeSessionStop: // the agent quits, its terminal stays
		rows, _ := pc.f.FakeBase.Sessions(context.Background(), "studio")
		for i := range rows {
			if rows[i].SessionID == str("session_id") {
				rows[i].Status = proto.StatusOffline
			}
		}
		pc.f.SetSessions("studio", rows...)
		return map[string]any{"stopped": true}, nil
	}
	return nil, fmt.Errorf("unexpected %s", method)
}

// called are the calls of method, in order.
func (pc *weeklyComputer) called(method string) []map[string]any {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	var out []map[string]any
	for _, c := range pc.calls {
		if c.method == method {
			out = append(out, c.params)
		}
	}
	return out
}

// weeklyRig is the daily rig on a Sunday after three, its computer set in the settings, the topics of topics(). sid
// and dir are the round's session and directory once it began (kept across a restart of the lane).
type weeklyRig struct {
	*organizeRig
	pc       *weeklyComputer
	sid, dir string
}

// weeklySessionsDown are the fake hubs whose computers' session lists do not read.
var weeklySessionsDown sync.Map

// Sessions is the base's, unless the test made the list unreadable (weeklySessionsDown).
func (f *fakeHub) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	if _, down := weeklySessionsDown.Load(f); down {
		return nil, errors.New("the computer's sessions do not read")
	}
	return f.FakeBase.Sessions(ctx, machine)
}

func newWeeklyRig(t *testing.T) *weeklyRig {
	t.Helper()
	g := newOrganizeRig(t)
	g.now = time.Date(2026, 12, 13, 3, 30, 0, 0, g.zone) // a Sunday
	w := &weeklyRig{organizeRig: g, pc: newWeeklyComputer(g.f)}
	g.f.SetDevices(assistantwire.Device{ID: "studio", Name: "Studio", Online: true, Reachable: true, Home: weeklyHome,
		ClaudeVersion: "2.1.300", ModelConfiguration: true})
	g.f.HandleCalls(w.pc.handle)
	g.c.kb.organizing.clock = g.r.clock // the routes' day is the lane's
	w.settings(func(d *kbOrganizingDoc) { d.Machine, d.Launcher = "studio", "claude" })
	w.topics()
	return w
}

// settings changes the stored document.
func (w *weeklyRig) settings(edit func(*kbOrganizingDoc)) {
	w.t.Helper()
	if _, err := w.c.putOrganizingEdit(context.Background(), func(d kbOrganizingDoc) kbOrganizingDoc {
		edit(&d)
		return d
	}, organizingExpect{}); err != nil {
		w.t.Fatal(err)
	}
}

// topics are a small knowledge base as the round finds it: beds (22 points, 20 under Soil, one under Watering and one
// at the root: Watering is too small), shed (32 points at its root: too many), compost and tools (a few, no threshold).
func (w *weeklyRig) topics() {
	var beds, shed []kb.TopicPoint
	for i := 1; i <= 20; i++ {
		beds = append(beds, pt(fmt.Sprintf("p%d", i), fmt.Sprintf("Soil note %d", i), "Soil"))
	}
	beds = append(beds, pt("p21", "Water at dawn", "Watering"), pt("p22", "Raised beds warm up early"))
	for i := 1; i <= 32; i++ {
		shed = append(shed, pt(fmt.Sprintf("p%d", i), fmt.Sprintf("Shed note %d", i)))
	}
	w.topic("beds", "Beds", beds...)
	w.topic("shed", "Shed", shed...)
	w.topic("compost", "Compost", pt("p1", "Turn the heap every week"), pt("p2", "Mix greens and browns"))
	w.topic("tools", "Tools", pt("p1", "Oil the shears"))
}

func (w *weeklyRig) state() *organizeWeekly { return w.r.weekly }

func (w *weeklyRig) run() *organizeRound {
	w.t.Helper()
	if w.r.weekly == nil || w.r.weekly.Run == nil {
		w.t.Fatal("no round in progress")
	}
	return w.r.weekly.Run
}

// phase is the weekly phase after one more lane run.
func (w *weeklyRig) step() string {
	w.t.Helper()
	w.lane()
	return w.state().Phase
}

// row edits the round's session as the computer lists it.
func (w *weeklyRig) row(edit func(*proto.Session)) {
	w.t.Helper()
	rows, _ := w.f.FakeBase.Sessions(context.Background(), "studio")
	for i := range rows {
		if rows[i].SessionID == w.sid {
			edit(&rows[i])
		}
	}
	w.f.SetSessions("studio", rows...)
}

// began has the lane start the round (the first run on Sunday: the daily tidy's first look, then the round).
func (w *weeklyRig) began() *organizeRound {
	w.t.Helper()
	if !w.lane() {
		w.t.Fatal("the lane did nothing")
	}
	if w.state().Phase != organizeWeeklyStarted {
		w.t.Fatalf("phase %q, waiting for %q", w.state().Phase, w.state().Wait)
	}
	w.sid, w.dir = w.run().Session, w.run().Dir
	return w.run()
}

// running brings the started round to running: its row done starting, working, ultracode on.
func (w *weeklyRig) running() {
	w.t.Helper()
	on := true
	w.row(func(s *proto.Session) { s.Starting, s.Status, s.Ultracode = false, proto.StatusWorking, &on })
	if p := w.step(); p != organizeWeeklyRunning {
		w.t.Fatalf("phase %q after the row came", p)
	}
}

// answer is the session done: list written to its directory, its last message answer, its row idle.
func (w *weeklyRig) answer(list, answer string) {
	w.t.Helper()
	w.pc.mu.Lock()
	w.pc.files[w.dir+"/"+organizeWeeklyList] = list
	w.pc.revision++
	w.pc.items = []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "go"}, {ID: "a1", Role: "assistant", Kind: proto.KindText, Text: answer}}
	w.pc.mu.Unlock()
	w.row(func(s *proto.Session) { s.Status = proto.StatusIdle })
}

// collected takes a finished round through its settling minute to collecting.
func (w *weeklyRig) collected() {
	w.t.Helper()
	if p := w.step(); p != organizeWeeklyRunning || w.run().Quiet.IsZero() {
		w.t.Fatalf("phase %q, quiet since %v", p, w.run().Quiet)
	}
	w.now = w.now.Add(organizeWeeklySettle + time.Second)
	if p := w.step(); p != organizeWeeklyCollecting {
		w.t.Fatalf("phase %q after the settling minute", p)
	}
}

// outcome is the last round's outcome in the history.
func (w *weeklyRig) outcome() organizeRoundSummary {
	w.t.Helper()
	if len(w.state().Runs) == 0 {
		w.t.Fatal("no round in the history")
	}
	return w.state().Runs[0]
}

// list is a round's list of these entries (each a JSON object).
func weeklyList(run string, entries ...string) string {
	return `{"run":"` + run + `","ops":[` + strings.Join(entries, ",") + `]}`
}

// weeklyFirstEntries are a first round's list: two topics' own edits, a group, three parents, a merge.
func weeklyFirstEntries() []string {
	return []string{
		`{"op":"fold_path","topic":"beds","path":["Watering"],"why":"one point"}`,
		`{"op":"move_points","topic":"beds","ids":["p22"],"to":["Soil"],"why":"about soil"}`,
		`{"op":"move_points","topic":"shed","ids":["p1","p2","p3"],"to":["Hooks"],"why":"what hangs on hooks"}`,
		`{"op":"new_group","slug":"garden","name":"Garden","note":"Everything outdoors","under":"","why":"a home for the beds"}`,
		`{"op":"attach","topic":"beds","under":"garden","why":"beds are the garden's"}`,
		`{"op":"attach","topic":"compost","under":"garden","why":"so is compost"}`,
		`{"op":"attach","topic":"tools","under":"shed","why":"the tools live in the shed"}`,
		`{"op":"merge","from":"compost","into":"beds","review":"unsure","why":"both about soil"}`,
	}
}

func weeklyAnswer(n int) string {
	return fmt.Sprintf("Tidied two topics and grouped the rest.\n\n`%s: %d`", organizeWeeklyMarker, n)
}

func (w *weeklyRig) batches() []kb.TopicBatch {
	w.t.Helper()
	b, err := w.e.AllTopicBatches()
	if err != nil {
		w.t.Fatal(err)
	}
	return b
}

func (w *weeklyRig) parentOf(slug string) string {
	w.t.Helper()
	t, ok := w.e.Store.Topic(slug)
	if !ok {
		w.t.Fatalf("no topic %s", slug)
	}
	return t.Parent
}

// A first round, step by step, one lane run a step: the inputs in a directory under the computer's home, the session
// started with ultracode, effort high, acceptEdits, its tab, title and id and no attachment; the row read until the
// session is finished and still; the list read back in chunks under its revision; what holds written. The groups and
// parents wait in one pending batch, the topics' own edits are written, the merge is only proposed.
func TestKBOrganizeWeeklyRound(t *testing.T) {
	w := newWeeklyRig(t)
	w.pc.chunk = 100 // the list comes back in many chunks
	run := w.began()

	// idle → started: the inputs, then the start.
	if !run.First || !slices.Equal(run.Topics, []string{"shed", "beds"}) || run.Limits.Ops != 200 || run.Limits.Minutes != 40 {
		t.Fatalf("round: first %v, topics %v, limits %+v", run.First, run.Topics, run.Limits)
	}
	if !strings.HasPrefix(run.Dir, weeklyHome+"/"+organizeWeeklyDir+"/w20261213-") || !strings.HasSuffix(run.Dir, run.ID) {
		t.Fatalf("directory %s for round %s", run.Dir, run.ID)
	}
	for _, name := range []string{"catalog.json", "candidates.json", "proposals.json", "topics/shed.json", "topics/beds.json"} {
		if _, ok := w.pc.files[run.Dir+"/"+name]; !ok {
			t.Errorf("%s was not written; files %v", name, slices.Sorted(func(yield func(string) bool) {
				for k := range w.pc.files {
					if !yield(k) {
						return
					}
				}
			}))
		}
	}
	var catalog struct {
		Run    string                       `json:"run"`
		First  bool                         `json:"first"`
		Topics []organizeWeeklyCatalogTopic `json:"topics"`
	}
	if err := json.Unmarshal([]byte(w.pc.files[run.Dir+"/catalog.json"]), &catalog); err != nil || catalog.Run != run.ID || !catalog.First || len(catalog.Topics) != 4 {
		t.Fatalf("catalog %+v %v", catalog, err)
	}
	var shed organizeWeeklyTopicDoc
	if err := json.Unmarshal([]byte(w.pc.files[run.Dir+"/topics/shed.json"]), &shed); err != nil || len(shed.Items) != 32 || len(shed.Hits) != 1 || shed.Hits[0].Code != "many_points" {
		t.Fatalf("shed's file: %d items, hits %v, %v", len(shed.Items), shed.Hits, err)
	}
	starts := w.pc.called(assistantwire.DeviceSessionStart)
	if len(starts) != 1 {
		t.Fatalf("%d starts", len(starts))
	}
	p := starts[0]
	for k, want := range map[string]any{"cwd": run.Dir, "launcher": "claude", "effort": "high", "ultracode": true,
		"permission_mode": "acceptEdits", "tab_name": "kb-organize-" + run.ID, "session_id": run.Session, "title": "整理知识导图（每周）"} {
		if p[k] != want {
			t.Errorf("session.start %s = %v, want %v", k, p[k], want)
		}
	}
	for _, k := range []string{"attachments", "images", "task_attachments", "model"} {
		if _, ok := p[k]; ok {
			t.Errorf("session.start carries %s", k)
		}
	}
	prompt, _ := p["prompt"].(string)
	for _, want := range []string{run.ID, "shed, beds", organizeWeeklyList, organizeWeeklyMarker, "model: 'sonnet'", "This is the first round",
		"at most 200 entries", "At most 12 agents", "your summary in Simplified Chinese."} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt lacks %q", want)
		}
	}
	if len(run.Session) != 36 || run.Prints["compost"] == "" || run.Prints["tools"] == "" {
		t.Fatalf("session %q, prints %v", run.Session, run.Prints)
	}
	prepared := maps.Clone(run.Prints)

	// started → running: the row has to be done starting.
	if p := w.step(); p != organizeWeeklyStarted {
		t.Fatalf("still starting, yet phase %q", p)
	}
	w.running()
	if run.Ultracode == nil || !*run.Ultracode {
		t.Fatal("the row's ultracode was not kept")
	}
	if p := w.step(); p != organizeWeeklyRunning { // working
		t.Fatalf("working, yet phase %q", p)
	}

	// running → collecting: finished, then still for a minute.
	w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
	w.collected()

	// collecting → applying: the list read in chunks, the count checked, every call dry-run, nothing written yet.
	if p := w.step(); p != organizeWeeklyApplying {
		t.Fatalf("phase %q after collecting: %+v", p, w.run().Tally)
	}
	if list := w.pc.files[run.Dir+"/"+organizeWeeklyList]; w.pc.chunks != (len(list)+99)/100 {
		t.Fatalf("a list of %d bytes was read in %d chunk(s) of 100", len(list), w.pc.chunks)
	}
	if w.pathsOf("beds")["p22"] != "" || len(w.batches()) != 0 {
		t.Fatal("collecting wrote something")
	}
	if len(w.run().Plan) != 8-1 { // beds' two edits go in one call
		t.Fatalf("plan: %+v", w.run().Plan)
	}

	// applying → idle: written through the interface.
	if p := w.step(); p != organizeWeeklyIdle {
		t.Fatalf("phase %q after applying", p)
	}
	sum := w.outcome()
	if sum.Outcome != organizeWeeklyDone || sum.Batch == "" || sum.Pending == "" || !sum.First {
		t.Fatalf("summary %+v", sum)
	}
	if sum.Tally.Listed != 8 || sum.Tally.Refused != 0 || sum.Tally.Applied != 3 || sum.Tally.Pending != 4 || sum.Tally.Proposed != 1 {
		t.Fatalf("tally %+v", sum.Tally)
	}
	paths := w.pathsOf("beds")
	if paths["p22"] != "Soil" || paths["p21"] != "" || w.pathsOf("shed")["p2"] != "Hooks" {
		t.Fatalf("the topics' own edits: beds %v, shed p2 %q", paths, w.pathsOf("shed")["p2"])
	}
	if w.parentOf("beds") != "" || w.parentOf("tools") != "" {
		t.Fatal("a parent was written in the first round")
	}
	// Every call that writes comes right after its own dry run, the first on a topic with the fingerprint the inputs were
	// made with; the groups and parents are pending, in one batch.
	firstOn := map[string]bool{}
	for i, c := range w.organizeCalls() {
		if c.o.DryRun {
			continue
		}
		before := w.organizeCalls()[max(i-1, 0)]
		if i == 0 || !before.o.DryRun || before.slug != c.slug || before.o.ExpectedFingerprint != c.o.ExpectedFingerprint {
			t.Errorf("call %d on %s was not right after its dry run", i, c.slug)
		}
		if c.o.NewGroup == nil && !firstOn[c.slug] && c.o.ExpectedFingerprint != prepared[c.slug] {
			t.Errorf("the first call on %s did not carry the fingerprint of the inputs", c.slug)
		}
		firstOn[c.slug] = true
		if grouping := c.o.Parent != nil || c.o.NewGroup != nil; grouping != c.o.Pending {
			t.Errorf("call on %s: pending %v", c.slug, c.o.Pending)
		}
	}
	if _, ok := w.e.Store.Topic("garden"); ok {
		t.Fatal("the group was made in the first round")
	}
	var pending, merge *kb.TopicBatch
	for _, b := range w.batches() {
		switch {
		case b.State == kbwire.TopicBatchPending && b.Edits[0].MergeInto != "":
			merge = &b
		case b.State == kbwire.TopicBatchPending:
			pending = &b
		}
		if b.By != kb.PipelineWriter {
			t.Errorf("batch %s by %s", b.ID, b.By)
		}
	}
	if pending == nil || string(pending.ID) != sum.Pending || len(pending.Edits) != 4 || pending.Edits[0].NewGroup == nil || pending.Why != organizeWeeklyFirstW {
		t.Fatalf("pending batch %+v", pending)
	}
	if merge == nil || merge.Edits[0].Topic != "compost" || merge.Edits[0].MergeInto != "beds" || !strings.Contains(merge.Why, "review: unsure") {
		t.Fatalf("merge proposal %+v", merge)
	}
	if w.state().Marks["beds"].Max != 22 || w.state().Ended.IsZero() || w.state().Week != "2026-12-13" {
		t.Fatalf("after the round: marks %v, ended %v, week %q", w.state().Marks, w.state().Ended, w.state().Week)
	}

	// The user confirms the grouping once: the group is made, the parents are theirs.
	if _, err := w.e.ConfirmTopicBatch("beds", pending.ID, w.now); err != nil {
		t.Fatal(err)
	}
	if w.parentOf("beds") != "garden" || w.parentOf("tools") != "shed" {
		t.Fatalf("after the confirmation: beds under %q, tools under %q", w.parentOf("beds"), w.parentOf("tools"))
	}
	if got := len(w.pc.called(organizeSessionStop)); got != 0 {
		t.Fatalf("a finished round's session was stopped %d time(s)", got)
	}
}

// A hub that stops in the middle of an applying slice sends no pending call twice: each one, and each call that opened a
// batch, is stored before the next goes out.
func TestKBOrganizeWeeklyStoresEveryPendingCall(t *testing.T) {
	w := newWeeklyRig(t)
	run := w.began()
	w.running()
	w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
	w.collected()
	w.step() // applying
	sent := 0
	next := w.r.organize
	w.r.organize = func(e *kb.Engine, slug string, o kb.TopicOrganize, now time.Time) (kb.TopicOrganizeResult, error) {
		if !o.DryRun && o.Pending {
			var stored organizeWeekly
			if _, err := w.f.Store().Setting(context.Background(), organizeWeeklyKey, &stored); err != nil || stored.Run == nil {
				t.Fatalf("stored state %+v %v", stored, err)
			}
			if sent > 0 && (stored.Run.Pending == "" || stored.Run.Next < 2+sent) { // the two direct calls, then the pending ones sent
				t.Errorf("pending call %d went out with the state stored at call %d, pending batch %q", sent+1, stored.Run.Next, stored.Run.Pending)
			}
			sent++
		}
		return next(e, slug, o, now)
	}
	if p := w.step(); p != organizeWeeklyIdle || sent != 4 {
		t.Fatalf("phase %q, %d pending call(s)", p, sent)
	}
}

// Every lane run is one step: the round never takes the lane for longer than a step, and a lane that starts again
// (the hub restarted) goes on from the stored state.
func TestKBOrganizeWeeklyGoesOnAfterARestart(t *testing.T) {
	w := newWeeklyRig(t)
	run := w.began()
	restart := func() { w.r.weekly, w.r.state = nil, nil }
	restart()
	w.running()
	restart()
	w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
	w.collected()
	restart()
	if p := w.step(); p != organizeWeeklyApplying {
		t.Fatalf("phase %q", p)
	}
	restart()
	if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != organizeWeeklyDone {
		t.Fatalf("phase %q, outcome %+v", p, w.outcome())
	}
	if len(w.pc.called(assistantwire.DeviceSessionStart)) != 1 {
		t.Fatal("a restart started the session again")
	}
	var stored organizeWeekly
	if ok, err := w.f.Store().Setting(context.Background(), organizeWeeklyKey, &stored); !ok || err != nil || stored.Phase != organizeWeeklyIdle || len(stored.Runs) != 1 {
		t.Fatalf("stored %+v %v %v", stored, ok, err)
	}
}

// A start refused for ultracode (ultracode_unsupported from the node, node_outdated from the devices) goes again once
// without it, with the prompt of a round with no workflow and the first serial topics only; the reason is kept.
func TestKBOrganizeWeeklyUltracodeRefused(t *testing.T) {
	for _, code := range []string{"ultracode_unsupported", proto.CodeNodeOutdated} {
		t.Run(code, func(t *testing.T) {
			w := newWeeklyRig(t)
			w.settings(func(d *kbOrganizingDoc) { d.Limits = &kbOrganizingLimits{WeeklySerialTopics: 1} })
			w.pc.refuse = []error{&rpc.Error{Code: code, Message: "no ultracode here"}}
			run := w.began()
			starts := w.pc.called(assistantwire.DeviceSessionStart)
			if len(starts) != 2 {
				t.Fatalf("%d starts", len(starts))
			}
			if starts[0]["ultracode"] != true || starts[1]["ultracode"] != nil || starts[1]["session_id"] != run.Session {
				t.Fatalf("starts: %v / %v", starts[0]["ultracode"], starts[1]["ultracode"])
			}
			prompt, _ := starts[1]["prompt"].(string)
			if !strings.Contains(prompt, "This session has no workflow") || strings.Contains(prompt, "model: 'sonnet'") {
				t.Fatalf("the second start's prompt is not a serial one:\n%s", prompt)
			}
			if !strings.Contains(run.Serial, code) || !slices.Equal(run.Topics, []string{"shed"}) {
				t.Fatalf("serial %q, topics %v", run.Serial, run.Topics)
			}
			w.running()
			// beds is not one of this round's topics any more: its own edits are refused; shed's are written.
			w.answer(weeklyList(run.ID, weeklyFirstEntries()[:3]...), weeklyAnswer(3))
			w.collected()
			w.step()
			w.step()
			if s := w.outcome(); s.Outcome != organizeWeeklyDone || !s.Serial || s.Tally.Reasons[organizeRefuseNotInRound] != 2 || s.Tally.Applied != 1 {
				t.Fatalf("summary %+v", s)
			}
		})
	}
	// Another refusal is not retried: the round ends, nothing started.
	w := newWeeklyRig(t)
	w.pc.refuse = []error{&rpc.Error{Code: "launcher_missing", Message: "no such launcher"}}
	w.lane()
	if len(w.pc.called(assistantwire.DeviceSessionStart)) != 1 || w.state().Run != nil || w.outcome().Outcome != organizeWeeklyStartFailed {
		t.Fatalf("starts %d, outcome %+v", len(w.pc.called(assistantwire.DeviceSessionStart)), w.outcome())
	}
}

// The answer's count is read from the whole of the last message: a page cuts an answer at 48 KB (full_size), and the
// count line at its end is only in the whole text, which session.item gives. A count that is not the list's writes
// nothing; so does an answer with no count.
func TestKBOrganizeWeeklyReadsTheWholeAnswer(t *testing.T) {
	long := strings.Repeat("A line of the list pasted into the answer.\n", 1500) // about 64 KB
	cut := func(w *weeklyRig, full string) {
		w.pc.mu.Lock()
		w.pc.items[1] = proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: full[:48<<10] + "…", FullSize: len(full)}
		w.pc.full["a1"] = full
		w.pc.mu.Unlock()
	}
	t.Run("whole", func(t *testing.T) {
		w := newWeeklyRig(t)
		run := w.began()
		w.running()
		w.answer(weeklyList(run.ID, weeklyFirstEntries()...), "")
		cut(w, long+weeklyAnswer(8))
		w.collected()
		if p := w.step(); p != organizeWeeklyApplying {
			t.Fatalf("phase %q, outcome %+v", p, w.state().Runs)
		}
		if got := w.pc.called(organizeSessionItem); len(got) != 1 || got[0]["item_id"] != "a1" {
			t.Fatalf("session.item calls %v", got)
		}
	})
	for name, full := range map[string]string{"another count": long + weeklyAnswer(7), "no count": long + "Done."} {
		t.Run(name, func(t *testing.T) {
			w := newWeeklyRig(t)
			run := w.began()
			w.running()
			w.answer(weeklyList(run.ID, weeklyFirstEntries()...), "")
			cut(w, full)
			w.collected()
			if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != organizeWeeklyMiscount {
				t.Fatalf("phase %q, outcome %+v", p, w.outcome())
			}
			if len(w.batches()) != 0 || w.pathsOf("beds")["p22"] != "" {
				t.Fatal("something was written")
			}
		})
	}
}

// A turn that is over is not the round's end while its workflow, a subagent or a background agent still runs, or
// someone is asked something; then it waits a minute more.
func TestKBOrganizeWeeklyWaitsForTheWorkflow(t *testing.T) {
	w := newWeeklyRig(t)
	run := w.began()
	w.running()
	w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
	for name, edit := range map[string]func(*proto.Session){
		"workflow running": func(s *proto.Session) {
			s.Workflows = []proto.Workflow{{RunID: "wf_1", Status: proto.WorkflowRunning, Running: true, AgentsStarted: 3}}
		},
		"subagent running": func(s *proto.Session) { s.Subagents = []proto.Subagent{{ID: "a1", Running: true}} },
		"background agent": func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "b1", Kind: proto.BackgroundTaskKindAgent}}
		},
		"background workflow task": func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "b2", Kind: proto.BackgroundTaskKindWorkflow}}
		},
		"still starting": func(s *proto.Session) { s.Starting = true },
	} {
		w.row(func(s *proto.Session) {
			s.Workflows, s.Subagents, s.Background, s.Starting = nil, nil, nil, false
			edit(s)
		})
		for range 2 {
			w.now = w.now.Add(2 * time.Minute)
			if p := w.step(); p != organizeWeeklyRunning || !w.run().Quiet.IsZero() {
				t.Fatalf("%s: phase %q, quiet since %v", name, p, w.run().Quiet)
			}
		}
	}
	w.row(func(s *proto.Session) {
		s.Workflows = []proto.Workflow{{RunID: "wf_1", Status: proto.WorkflowCompleted, AgentsStarted: 3, AgentsDone: 3}}
		s.Subagents, s.Background, s.Starting = []proto.Subagent{{ID: "a1"}}, nil, false
	})
	w.collected()
	if w.run().Agents != 4 {
		t.Fatalf("agents seen: %d", w.run().Agents)
	}
}

// Past its minutes, the round's session is stopped as a timeout (session.stop with stop_cause timeout) and nothing of
// it is written, the list there or not.
func TestKBOrganizeWeeklyTimesOut(t *testing.T) {
	w := newWeeklyRig(t)
	run := w.began()
	w.running()
	w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
	w.row(func(s *proto.Session) { s.Status = proto.StatusWorking }) // the list is there, the session works on
	w.now = w.now.Add(41 * time.Minute)
	if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != organizeWeeklyTimedOut {
		t.Fatalf("phase %q, outcome %+v", p, w.outcome())
	}
	stops := w.pc.called(organizeSessionStop)
	if len(stops) != 1 || stops[0]["session_id"] != run.Session || stops[0]["stop_cause"] != "timeout" {
		t.Fatalf("stops %v", stops)
	}
	if len(w.batches()) != 0 || len(w.pc.called(organizeFileChunk)) != 0 {
		t.Fatal("a timed-out round was read or written")
	}
}

// A session the user stopped, one that quit, one whose row is gone writes nothing, and the lane stops nothing of
// theirs. A row that cannot be read is waited for, within the round's minutes.
func TestKBOrganizeWeeklyStoppedByTheUser(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*proto.Session)
		want string
	}{
		"stopped by the user": {func(s *proto.Session) {
			s.Status = proto.StatusIdle
			s.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopUser}
		}, organizeWeeklyStopped},
		"quit":        {func(s *proto.Session) { s.Status = proto.StatusOffline }, organizeWeeklyStopped},
		"interrupted": {func(s *proto.Session) { s.Status = proto.StatusInterrupted }, organizeWeeklyStopped},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeeklyRig(t)
			run := w.began()
			w.running()
			w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
			w.row(tc.edit)
			if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != tc.want {
				t.Fatalf("phase %q, outcome %+v", p, w.outcome())
			}
			if len(w.pc.called(organizeSessionStop)) != 0 || len(w.batches()) != 0 {
				t.Fatal("the lane stopped the session, or wrote")
			}
		})
	}
	t.Run("gone", func(t *testing.T) {
		w := newWeeklyRig(t)
		run := w.began()
		w.running()
		w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
		w.f.SetSessions("studio") // the user closed it
		if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != organizeWeeklyGone || len(w.batches()) != 0 {
			t.Fatalf("phase %q, outcome %+v", p, w.outcome())
		}
	})
	t.Run("unread", func(t *testing.T) {
		w := newWeeklyRig(t)
		w.began()
		w.running()
		weeklySessionsDown.Store(w.f, true) // the computer's list does not read
		t.Cleanup(func() { weeklySessionsDown.Delete(w.f) })
		w.now = w.now.Add(10 * time.Minute)
		if p := w.step(); p != organizeWeeklyRunning {
			t.Fatalf("an unread row ended the round: %q", p)
		}
		w.now = w.now.Add(31 * time.Minute)
		if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != organizeWeeklyTimedOut {
			t.Fatalf("phase %q, outcome %+v", p, w.outcome())
		}
	})
	t.Run("never came", func(t *testing.T) {
		w := newWeeklyRig(t)
		w.began()
		w.f.SetSessions("studio")
		if p := w.step(); p != organizeWeeklyStarted {
			t.Fatalf("phase %q right after the start", p)
		}
		w.now = w.now.Add(organizeWeeklyStartWait + time.Second)
		if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != organizeWeeklyMissing {
			t.Fatalf("phase %q, outcome %+v", p, w.outcome())
		}
	})
}

// A session that waits for someone (a permission, a question) is given ten minutes, then stopped as a timeout, with
// nothing written; one whose turn ended in an error writes nothing either.
func TestKBOrganizeWeeklyWaitsOnTheUser(t *testing.T) {
	w := newWeeklyRig(t)
	w.began()
	w.running()
	w.row(func(s *proto.Session) { s.Status, s.PendingInteractions = proto.StatusBlocked, 1 })
	if p := w.step(); p != organizeWeeklyRunning || w.run().Blocked.IsZero() {
		t.Fatalf("phase %q", p)
	}
	w.now = w.now.Add(organizeWeeklyStuck)
	if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != organizeWeeklyWaited {
		t.Fatalf("phase %q, outcome %+v", p, w.outcome())
	}
	if stops := w.pc.called(organizeSessionStop); len(stops) != 1 || stops[0]["stop_cause"] != "timeout" {
		t.Fatalf("stops %v", stops)
	}

	w = newWeeklyRig(t)
	run := w.began()
	w.running()
	w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
	w.row(func(s *proto.Session) { s.TurnError = "API Error: overloaded" })
	if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != organizeWeeklyTurnError || len(w.batches()) != 0 {
		t.Fatalf("phase %q, outcome %+v", p, w.outcome())
	}
}

// A topic that changed after the inputs were made is given up whole (its fingerprint is not the one the round read);
// the other topics' calls are written.
func TestKBOrganizeWeeklyStaleTopicIsDropped(t *testing.T) {
	w := newWeeklyRig(t)
	run := w.began()
	w.running()
	w.answer(weeklyList(run.ID, weeklyFirstEntries()[:3]...), weeklyAnswer(3))
	w.points("beds", append(w.e.Store.TopicPoints("beds"), pt("p23", "A point filed while the session ran"))...)
	w.collected()
	w.step()
	w.step()
	s := w.outcome()
	if s.Outcome != organizeWeeklyDone || s.Tally.Stale != 1 || s.Tally.Applied != 1 {
		t.Fatalf("summary %+v", s)
	}
	if p := w.pathsOf("beds"); p["p22"] != "" || p["p21"] != "Watering" {
		t.Fatalf("the changed topic was written: %v", p)
	}
	if w.pathsOf("shed")["p1"] != "Hooks" {
		t.Fatal("the other topic was not written")
	}
}

// The limits are the round's: entries past the list's limit, merges past theirs, a topic's own edits outside the
// round, an edit the interface has not, a merge its review said is none, all refused before anything is sent; the
// round's topics, and its files' sizes, kept to theirs; a session that starts more agents than it may is stopped.
func TestKBOrganizeWeeklyLimits(t *testing.T) {
	w := newWeeklyRig(t)
	w.settings(func(d *kbOrganizingDoc) {
		d.Limits = &kbOrganizingLimits{WeeklyTopics: 1, WeeklyFirstOps: 4, WeeklyMerges: 1, WeeklyFirstTopicKB: 1, WeeklyFirstMainKB: 2}
	})
	run := w.began()
	if !slices.Equal(run.Topics, []string{"shed"}) {
		t.Fatalf("topics %v", run.Topics)
	}
	var shed organizeWeeklyTopicDoc
	text := w.pc.files[run.Dir+"/topics/shed.json"]
	if err := json.Unmarshal([]byte(text), &shed); err != nil || len(text) > 1<<10 || shed.LeftOut == 0 || len(shed.Items) == 0 {
		t.Fatalf("shed's file: %d bytes, %d items, %d left out, %v", len(text), len(shed.Items), shed.LeftOut, err)
	}
	main := 0
	for _, f := range []string{"catalog.json", "candidates.json", "proposals.json"} {
		main += len(w.pc.files[run.Dir+"/"+f])
	}
	if main > 2<<10 {
		t.Fatalf("the main files are %d bytes", main)
	}
	if _, ok := w.pc.files[run.Dir+"/topics/beds.json"]; ok {
		t.Fatal("a topic past the round's limit was written")
	}
	w.running()
	list := weeklyList(run.ID,
		`{"op":"move_points","topic":"beds","ids":["p22"],"to":["Soil"],"why":"not in the round"}`,
		`{"op":"rename_topic","topic":"shed","name":"Workshop","why":"no such edit"}`,
		`{"op":"merge","from":"compost","into":"beds","review":"not_same","why":"not one"}`,
		`{"op":"merge","from":"tools","into":"shed","review":"same","why":"one"}`,
		`{"op":"merge","from":"compost","into":"shed","review":"same","why":"past the merges"}`,
		`{"op":"move_points","topic":"shed","ids":["p1"],"to":["Hooks"],"why":"one"}`,
		`{"op":"move_points","topic":"shed","ids":["p2"],"to":["Hooks"],"why":"two"}`,
		`{"op":"move_points","topic":"shed","ids":["p3"],"to":["Hooks"],"why":"three"}`,
		`{"op":"move_points","topic":"shed","ids":["p4"],"to":["Hooks"],"why":"past the entries"}`,
	)
	w.answer(list, weeklyAnswer(9))
	w.collected()
	w.step()
	w.step()
	s := w.outcome()
	want := map[string]int{organizeRefuseNotInRound: 1, organizeRefuseUnsupported: 1, organizeRefuseNotSame: 1, organizeRefuseOverLimit: 2}
	for k, n := range want {
		if s.Tally.Reasons[k] != n {
			t.Errorf("refused for %s: %d, want %d (%v)", k, s.Tally.Reasons[k], n, s.Tally.Reasons)
		}
	}
	if s.Tally.Refused != 5 || s.Tally.Proposed != 1 || s.Tally.Applied != 3 || w.pathsOf("shed")["p4"] != "" {
		t.Fatalf("summary %+v", s)
	}

	// More agents than the limit: stopped as a timeout, nothing written.
	w = newWeeklyRig(t)
	w.settings(func(d *kbOrganizingDoc) { d.Limits = &kbOrganizingLimits{WeeklyAgents: 2} })
	w.began()
	w.running()
	w.row(func(s *proto.Session) {
		s.Workflows = []proto.Workflow{{RunID: "wf_1", Status: proto.WorkflowRunning, Running: true, AgentsStarted: 3}}
	})
	if p := w.step(); p != organizeWeeklyIdle || w.outcome().Outcome != organizeWeeklyTooMany {
		t.Fatalf("phase %q, outcome %+v", p, w.outcome())
	}
	if stops := w.pc.called(organizeSessionStop); len(stops) != 1 || stops[0]["stop_cause"] != "timeout" {
		t.Fatalf("stops %v", stops)
	}
}

// A later round (the user set a parent by hand) writes the groups and parents: no pending batch. It looks only into the
// topics that changed since the round before.
func TestKBOrganizeWeeklyLaterRoundWritesParents(t *testing.T) {
	w := newWeeklyRig(t)
	r := httptest.NewRequest("PUT", "/api/v1/kb/topics/compost", strings.NewReader(`{"parent":"beds"}`))
	rec := httptest.NewRecorder()
	serveHTTP(w.c, rec, r)
	if rec.Code/100 != 2 || w.parentOf("compost") != "beds" {
		t.Fatalf("the user's parent: HTTP %d %s", rec.Code, rec.Body)
	}
	run := w.began()
	if run.First || run.Limits.Ops != 60 || run.Limits.TopicBytes != 9<<10 {
		t.Fatalf("first %v, limits %+v", run.First, run.Limits)
	}
	w.running()
	list := weeklyList(run.ID,
		`{"op":"new_group","slug":"garden","name":"Garden","note":"Everything outdoors","why":"a home"}`,
		`{"op":"attach","topic":"beds","under":"garden","why":"beds are the garden's"}`,
		`{"op":"attach","topic":"compost","under":"garden","why":"the user put it under beds"}`,
	)
	w.answer(list, weeklyAnswer(3))
	w.collected()
	w.step()
	w.step()
	s := w.outcome()
	if s.First || s.Pending != "" || s.Tally.Pending != 0 || s.Tally.Dropped != 1 {
		t.Fatalf("summary %+v", s)
	}
	if w.parentOf("beds") != "garden" || w.parentOf("compost") != "beds" {
		t.Fatalf("beds under %q, compost under %q", w.parentOf("beds"), w.parentOf("compost"))
	}
	if g, ok := w.e.Store.Topic("garden"); !ok || g.Name != "Garden" {
		t.Fatal("the group was not made")
	}

	// A week later nothing changed: nothing to look at, the week is skipped without a session.
	w.now = w.now.AddDate(0, 0, 7)
	starts := len(w.pc.called(assistantwire.DeviceSessionStart))
	for range 3 {
		w.lane()
	}
	if len(w.pc.called(assistantwire.DeviceSessionStart)) != starts || w.state().Wait != organizeWeeklyNothing {
		t.Fatalf("a week with nothing new: wait %q", w.state().Wait)
	}
}

// With no computer or launcher in the settings, an unknown or away computer, one with no home, the launcher gone,
// another agent's launcher or Claude's desktop app, a Claude Code without ultracode, or a model its node takes none
// of: the week is skipped, saying why, without a session; the same Sunday is not tried again, the next one is.
func TestKBOrganizeWeeklySkipsTheWeek(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*kbOrganizingDoc)
		dev  func(*assistantwire.Device)
		want string
	}{
		"no computer":      {func(d *kbOrganizingDoc) { d.Machine = "" }, nil, organizeWeeklyNoMachine},
		"no launcher":      {func(d *kbOrganizingDoc) { d.Launcher = "" }, nil, organizeWeeklyNoMachine},
		"unknown computer": {func(d *kbOrganizingDoc) { d.Machine = "laptop" }, nil, organizeWeeklyUnknown},
		"away":             {nil, func(d *assistantwire.Device) { d.Online = false }, organizeWeeklyOffline},
		"unreachable":      {nil, func(d *assistantwire.Device) { d.Reachable = false }, organizeWeeklyOffline},
		"no home":          {nil, func(d *assistantwire.Device) { d.Home = "" }, organizeWeeklyNoHome},
		"old claude code":  {nil, func(d *assistantwire.Device) { d.ClaudeVersion = "2.1.200" }, organizeWeeklyOldClaude},
		"launcher gone":    {func(d *kbOrganizingDoc) { d.Launcher = "claude-work" }, nil, organizeWeeklyNoLauncher},
		"codex":            {func(d *kbOrganizingDoc) { d.Launcher = "codex" }, nil, organizeWeeklyNotClaude},
		"desktop app":      {func(d *kbOrganizingDoc) { d.Launcher = "claude-desktop" }, nil, organizeWeeklyNotClaude},
		"model":            {func(d *kbOrganizingDoc) { d.Model = "a-model" }, func(d *assistantwire.Device) { d.ModelConfiguration = false }, organizeWeeklyNoModel},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeeklyRig(t)
			if tc.set != nil {
				w.settings(tc.set)
			}
			if tc.dev != nil {
				d, _ := w.f.Device(context.Background(), "studio")
				tc.dev(&d)
				w.f.SetDevices(d)
			}
			if !w.lane() || w.state().Run != nil || w.state().Wait != tc.want || w.outcome().Outcome != "skipped" || w.outcome().Reason != tc.want {
				t.Fatalf("wait %q, runs %+v", w.state().Wait, w.state().Runs)
			}
			if len(w.pc.called(assistantwire.DeviceSessionStart)) != 0 || len(w.pc.called(organizeFileWrite)) != 0 {
				t.Fatal("a skipped week wrote inputs or started a session")
			}
			w.now = w.now.Add(time.Hour)
			if w.lane(); len(w.state().Runs) != 1 {
				t.Fatalf("the same Sunday was tried again: %+v", w.state().Runs)
			}
			w.settings(func(d *kbOrganizingDoc) { d.Machine, d.Launcher, d.Model = "studio", "claude", "" })
			w.f.SetDevices(assistantwire.Device{ID: "studio", Online: true, Reachable: true, Home: weeklyHome, ClaudeVersion: "v2.1.284"})
			w.now = w.now.AddDate(0, 0, 7)
			w.lane() // the next Sunday's daily tidy
			w.lane()
			if w.state().Run == nil {
				t.Fatalf("the next Sunday did not start a round: wait %q", w.state().Wait)
			}
		})
	}
}

// When a round is due: the user's Sunday from 03:00, once a Sunday, a week after the last round ended, and once the
// day's daily tidy has been through the day.
func TestKBOrganizeWeeklyWhenDue(t *testing.T) {
	zone, _ := time.LoadLocation("Asia/Shanghai")
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, zone) }
	for name, tc := range map[string]struct {
		w    organizeWeekly
		now  time.Time
		want bool
	}{
		"saturday":           {organizeWeekly{}, at(12, 10, 0), false},
		"sunday before 3":    {organizeWeekly{}, at(13, 2, 59), false},
		"sunday at 3":        {organizeWeekly{}, at(13, 3, 0), true},
		"monday":             {organizeWeekly{}, at(14, 3, 0), false},
		"this sunday's done": {organizeWeekly{Week: "2026-12-13"}, at(13, 9, 0), false},
		"a week after":       {organizeWeekly{Week: "2026-12-06", Ended: at(6, 3, 40)}, at(13, 3, 41), true},
		"less than a week":   {organizeWeekly{Week: "2026-12-06", Ended: at(6, 3, 40)}, at(13, 3, 39), false},
		"a manual saturday":  {organizeWeekly{Ended: at(12, 10, 0)}, at(13, 3, 30), false},
	} {
		if _, due := organizeWeeklyDue(&tc.w, tc.now, tc.now); due != tc.want {
			t.Errorf("%s: due %v", name, due)
		}
	}
	sunday := at(13, 4, 0)
	for name, tc := range map[string]struct {
		st   *organizeDaily
		want bool
	}{
		"never ran":                   {nil, false},
		"done today":                  {&organizeDaily{Today: organizeDay{Day: "2026-12-13", Done: true}}, true},
		"done yesterday":              {&organizeDaily{Today: organizeDay{Day: "2026-12-12", Done: true}}, false},
		"switched on today":           {&organizeDaily{Baseline: at(13, 3, 10)}, true},
		"nothing new today":           {&organizeDaily{Wait: organizeWaitContent, Checked: at(13, 3, 5)}, true},
		"nothing new before":          {&organizeDaily{Wait: organizeWaitContent, Checked: at(12, 23, 0)}, false},
		"waiting for the topics lane": {&organizeDaily{Wait: organizeWaitTopics, Today: organizeDay{Day: "2026-12-13"}}, false},
	} {
		if got := organizeDailySettled(tc.st, sunday); got != tc.want {
			t.Errorf("%s: settled %v", name, got)
		}
	}

	// A round waits for the day's daily tidy, for the topics lane and for the user.
	w := newWeeklyRig(t)
	w.r.topics = &kbScans{}
	w.lane()
	if w.state().Run != nil || w.state().Wait != organizeWaitTopics {
		t.Fatalf("with the topics lane not through, wait %q", w.state().Wait)
	}
}

// While a round is in progress the daily tidy waits for it; turned off (the switch, or the weekly one), the round's
// session is stopped as the user's and nothing of it is written, and the daily tidy goes on.
func TestKBOrganizeWeeklySwitchedOff(t *testing.T) {
	w := newWeeklyRig(t)
	run := w.began()
	w.running()
	if w.r.state == nil || w.r.state.Wait != organizeWaitWeekly {
		t.Fatalf("the daily tidy's wait: %+v", w.r.state)
	}
	w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
	off := false
	w.settings(func(d *kbOrganizingDoc) { d.Weekly = &off })
	w.lane()
	if w.state().Run != nil || w.outcome().Outcome != organizeWeeklySwitchedOff || len(w.batches()) != 0 {
		t.Fatalf("outcome %+v", w.outcome())
	}
	stops := w.pc.called(organizeSessionStop)
	if len(stops) != 1 || stops[0]["stop_cause"] != nil {
		t.Fatalf("stops %v", stops)
	}

	w = newWeeklyRig(t)
	w.began()
	w.switchOn(false)
	if w.lane() != true || w.state().Run != nil || w.outcome().Outcome != organizeWeeklySwitchedOff {
		t.Fatalf("outcome %+v", w.outcome())
	}
	if w.lane() { // off, and no round: nothing
		t.Fatal("the lane worked while off")
	}
}

// The user's "now": POST /api/v1/kb/organizing/run starts a round at the next lane run, whatever the day, once a day;
// GET says where the weekly pass stands. Both are the user's alone.
func TestKBOrganizeWeeklyRunRoutes(t *testing.T) {
	w := newWeeklyRig(t)
	w.now = time.Date(2026, 12, 15, 10, 0, 0, 0, w.zone) // a Tuesday
	call := func(method, role string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/kb/organizing/run", nil)
		if role != "" {
			r.Header.Set(assistantwire.RoleHeader, role)
		}
		rec := httptest.NewRecorder()
		serveHTTP(w.c, rec, r)
		return rec
	}
	for _, role := range []string{roleExtension, "readonly"} {
		for _, m := range []string{"GET", "POST"} {
			if rec := call(m, role); rec.Code != 403 {
				t.Errorf("%s as %s: HTTP %d", m, role, rec.Code)
			}
		}
	}
	if rec := call("GET", "full"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"phase":"idle"`) {
		t.Fatalf("GET: %d %s", rec.Code, rec.Body)
	}
	w.lane()
	if w.state().Run != nil {
		t.Fatal("a Tuesday started a round")
	}
	if rec := call("POST", ""); rec.Code != 202 {
		t.Fatalf("POST: %d %s", rec.Code, rec.Body)
	}
	w.lane()
	run := w.run()
	if !run.Manual || w.state().Manual == "" {
		t.Fatalf("manual %v, day %q", run.Manual, w.state().Manual)
	}
	if rec := call("POST", ""); rec.Code != 409 {
		t.Fatalf("a second POST while a round runs: %d", rec.Code)
	}
	rec := call("GET", "")
	var got organizeWeekly
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Phase != organizeWeeklyStarted || got.Run == nil || got.Run.Prints != nil {
		t.Fatalf("GET during the round: %s", rec.Body)
	}
	w.f.SetSessions("studio")
	w.now = w.now.Add(organizeWeeklyStartWait + time.Second)
	w.lane()
	if w.state().Run != nil {
		t.Fatal("the round did not end")
	}
	if rec := call("POST", ""); rec.Code != 409 {
		t.Fatalf("a second manual round the same day: %d", rec.Code)
	}
	off := false
	w.settings(func(d *kbOrganizingDoc) { d.Weekly = &off })
	if rec := call("POST", ""); rec.Code != 409 {
		t.Fatalf("POST with the weekly tidy off: %d", rec.Code)
	}
	for _, pattern := range []string{"GET /api/v1/kb/organizing/run", "POST /api/v1/kb/organizing/run"} {
		if !slices.Contains(assistantwire.Routes, pattern) {
			t.Errorf("%s is not among the relayed routes", pattern)
		}
	}
}

// A list that changes while it is read is read again at the next run; one that is not there, or not this round's,
// writes nothing.
func TestKBOrganizeWeeklyList(t *testing.T) {
	w := newWeeklyRig(t)
	w.pc.chunk, w.pc.changeAt = 200, 2
	run := w.began()
	w.running()
	w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
	w.collected()
	if p := w.step(); p != organizeWeeklyCollecting || w.run().Tries != 1 {
		t.Fatalf("a list that changed while read: phase %q, tries %d", p, w.run().Tries)
	}
	if p := w.step(); p != organizeWeeklyApplying {
		t.Fatalf("read again: phase %q", p)
	}
	for name, list := range map[string]string{
		"not there":         "",
		"another round's":   weeklyList("w20261206-000000", weeklyFirstEntries()...),
		"not a list at all": "the session wrote its notes here",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeeklyRig(t)
			run := w.began()
			w.running()
			w.answer(list, weeklyAnswer(8))
			if list == "" {
				w.pc.mu.Lock()
				delete(w.pc.files, run.Dir+"/"+organizeWeeklyList)
				w.pc.mu.Unlock()
			}
			w.collected()
			if p := w.step(); p != organizeWeeklyIdle || len(w.batches()) != 0 {
				t.Fatalf("phase %q, outcome %+v", p, w.outcome())
			}
		})
	}
}

// The plan: one topic's edits to a call, sixty at most; then groups, parents, merges; a group's parent and a parent
// under a group of the round wait for that group's call; in the first round groups and parents are pending.
func TestKBOrganizeWeeklyPlan(t *testing.T) {
	run := &organizeRound{First: true, Topics: []string{"shed"}, Prints: map[string]string{"shed": "f1", "beds": "f2"},
		Limits: organizeWeeklyLimits{Ops: 200, Merges: 10}}
	var list []organizeWeeklyEntry
	for i := range 61 {
		list = append(list, organizeWeeklyEntry{Op: "move_points", Topic: "shed", IDs: []string{fmt.Sprintf("p%d", i+1)}, To: []string{"Hooks"}})
	}
	under := "garden"
	top := ""
	list = append(list,
		organizeWeeklyEntry{Op: "new_group", Slug: "garden", Name: "Garden"},
		organizeWeeklyEntry{Op: "new_group", Slug: "orchard", Name: "Orchard", Under: &under},
		organizeWeeklyEntry{Op: "attach", Topic: "beds", Under: &under},
		organizeWeeklyEntry{Op: "attach", Topic: "beds", Under: &top},
		organizeWeeklyEntry{Op: "new_group", Slug: "garden", Name: "Garden again"},
		organizeWeeklyEntry{Op: "attach", Topic: "shed"},
		organizeWeeklyEntry{Op: "delete_empty", Topic: "beds"},
	)
	calls, tally := organizeWeeklyPlan(list, run, false)
	kinds := make([]string, len(calls))
	for i, c := range calls {
		kinds[i] = fmt.Sprintf("%s:%s:%d:%v:%v", c.Kind, c.Topic, c.Entries, c.Pending, c.After)
	}
	want := []string{"edit:shed:60:false:false", "edit:shed:1:false:false", "group:garden:1:true:false", "group:orchard:1:true:true", "edit:beds:1:true:true"}
	if !slices.Equal(kinds, want) {
		t.Fatalf("calls %v, want %v", kinds, want)
	}
	if tally.Refused != 4 || tally.Reasons[organizeRefuseTwice] != 2 || tally.Reasons[organizeRefuseIncomplete] != 1 || tally.Reasons[organizeRefuseUnsupported] != 1 {
		t.Fatalf("tally %+v", tally)
	}
	if _, tally := organizeWeeklyPlan(list[61:64], run, true); tally.Reasons[organizeRefuseGrouping] != 3 {
		t.Fatalf("with a grouping waiting: %+v", tally)
	}
}

// The weekly pass reads topics through the store's readers and writes through the topic organizing interface alone:
// of the store it calls only readers; of the engine only Get, OrganizeTopic, ProposeTopicMerge, AllTopicBatches and the
// user's last edit; nothing that applies, puts, forgets, confirms, rejects or undoes. It writes as the pipeline.
func TestKBOrganizeWeeklyWritesOnlyThroughTheInterface(t *testing.T) {
	files := []string{"kb_organize_weekly.go", "kb_organize_weekly_input.go", "kb_organize_weekly_land.go"}
	storeReaders := map[string]bool{"Topics": true, "TopicPoints": true, "Topic": true}
	engineMethods := map[string]bool{"Get": true, "OrganizeTopic": true, "ProposeTopicMerge": true, "AllTopicBatches": true, "TopicEditedByUserAt": true}
	var storeCalls, engineCalls int
	all := ""
	for _, name := range files {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch x := sel.X.(type) {
			case *ast.SelectorExpr:
				if x.Sel.Name == "Store" {
					storeCalls++
					if !storeReaders[sel.Sel.Name] {
						t.Errorf("%s: the weekly pass calls Store.%s", fset.Position(call.Pos()), sel.Sel.Name)
					}
				}
			case *ast.Ident:
				if x.Name == "e" {
					engineCalls++
					if !engineMethods[sel.Sel.Name] {
						t.Errorf("%s: the weekly pass calls the engine's %s", fset.Position(call.Pos()), sel.Sel.Name)
					}
				}
			}
			return true
		})
		src, _ := os.ReadFile(name)
		all += string(src)
	}
	if storeCalls == 0 || engineCalls == 0 {
		t.Fatalf("the check saw %d store call(s) and %d engine call(s)", storeCalls, engineCalls)
	}
	if strings.Count(all, ".OrganizeTopic(") != 1 || strings.Count(all, ".ProposeTopicMerge(") != 1 || strings.Count(all, "kb.PipelineWriter, ") != 2 {
		t.Fatal("the interface is not called once each, as the pipeline")
	}
	for _, banned := range []string{"ConfirmTopicBatch", "RejectTopicBatch", "UndoTopicBatch", "ApplyUser", "ApplyExtension"} {
		if strings.Contains(all, banned) {
			t.Errorf("the weekly pass names %s", banned)
		}
	}
}
