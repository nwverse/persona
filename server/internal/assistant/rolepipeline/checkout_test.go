package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
)

// gitCheckout is a real checkout, read through the node's own git.status.
type gitCheckout struct {
	t    *testing.T
	dir  string
	fail error
	// onRead runs while the checkout is being read.
	onRead func()
	reads  int
}

func newGitCheckout(t *testing.T) *gitCheckout {
	t.Helper()
	g := &gitCheckout{t: t, dir: t.TempDir()}
	g.git("init", "-q", "-b", "main")
	g.write("work.txt", "first\n")
	g.commit("the work under review")
	return g
}

func (g *gitCheckout) git(args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", g.dir, "-c", "user.name=dev", "-c", "user.email=dev@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (g *gitCheckout) write(name, text string) {
	g.t.Helper()
	if err := os.WriteFile(filepath.Join(g.dir, name), []byte(text), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitCheckout) commit(message string) string {
	g.git("add", "-A")
	g.git("commit", "-q", "-m", message)
	return g.head()
}

func (g *gitCheckout) head() string { return g.git("rev-parse", "HEAD") }

func (g *gitCheckout) Call(ctx context.Context, machine, method string, params, out any) error {
	if method != "git.status" {
		return nil
	}
	g.reads++
	if g.onRead != nil {
		g.onRead()
	}
	if g.fail != nil {
		return g.fail
	}
	cwd := params.(map[string]any)["cwd"].(string)
	if machine != "box" || cwd != g.dir {
		return errors.New("not the author's checkout: " + machine + " " + cwd)
	}
	status, err := new(gitops.Service).GitStatus(ctx, cwd)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// reviewOf is a pipeline whose author made g's commit there and whose review is at work, begun on what g holds now; three
// stages, or two seats.
func reviewOf(t *testing.T, g *gitCheckout, seats bool) (*assistantwire.RolePipeline, func(role, verdict string) assistantwire.RolePipelineReceipt) {
	t.Helper()
	now := time.Now().Add(-time.Hour)
	stages := []assistantwire.RolePipelineStage{
		{Role: "@dev", Kind: assistantwire.RoleStageImplement, Prompt: "fix it"},
		{Role: "@review", Kind: assistantwire.RoleStageReview, Prompt: "check it"},
		{Role: "@dev", Kind: assistantwire.RoleStageImplement, Prompt: "ship it"},
	}
	if seats {
		stages[1].ParallelRoles = []assistantwire.CollaborationRoleSlug{"@review", "@qa"}
	}
	p, err := Normalize("t1", "Fix", assistantwire.RolePipelineStartRequest{Stages: stages}, 2, now, parallelRoles())
	if err != nil {
		t.Fatal(err)
	}
	BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "s_dev", Agent: "claude", Cwd: g.dir}, now)
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{Kind: assistantwire.RoleReceiptDone, Head: g.head()}, now); err != nil {
		t.Fatal(err)
	}
	p.HandoffPending = false
	if seats {
		for _, role := range []string{"@review", "@qa"} {
			SeatStarted(p, 1, assistantwire.CollaborationRoleSlug(role), "box", assistantwire.RolePipelineSessionID("s_"+role[1:]), now)
		}
	} else {
		BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 1, MachineID: "box", SessionID: "s_review", Agent: "agy", Cwd: g.dir, ReadOnly: true}, now)
	}
	p.ReviewStart = readCheckout(t.Context(), g, p, now)
	g.reads = 0
	head := LastProducedHead(p)
	return p, func(role, verdict string) assistantwire.RolePipelineReceipt {
		in := assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: verdict,
			Summary: role + " read every line", Findings: []string{"a nit in work.txt"}}
		if seats {
			in.SeatRole = assistantwire.CollaborationRoleSlug(role)
		}
		return in
	}
}

func submit(g *gitCheckout, store *testCASStore, in assistantwire.RolePipelineReceipt) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return ApplyReceipt(store.load, store.save, func(p *assistantwire.RolePipeline) *assistantwire.RolePipelineCheckout {
		return readCheckout(context.Background(), g, p, time.Now())
	}, in, 0, time.Now())
}

// what makes a pass worthless when it happens during a review that began on a clean checkout; nothing in it is ever touched.
var checkoutFaults = []struct {
	name, want string
	spoil      func(g *gitCheckout)
}{
	{"tracked file changed", ".M work.txt", func(g *gitCheckout) { g.write("work.txt", "edited by a reviewer\n") }},
	{"tracked file staged", "M. work.txt", func(g *gitCheckout) { g.write("work.txt", "staged\n"); g.git("add", "work.txt") }},
	{"tracked file deleted", ".D work.txt", func(g *gitCheckout) { g.remove("work.txt") }},
	{"new file staged", "A. more.txt", func(g *gitCheckout) { g.write("more.txt", "new\n"); g.git("add", "more.txt") }},
	{"another commit", "not at", func(g *gitCheckout) { g.write("work.txt", "more\n"); g.commit("one more") }},
	{"another branch", "not at", func(g *gitCheckout) {
		g.git("checkout", "-q", "--orphan", "other")
		g.commit("elsewhere")
	}},
	{"unreadable", "could not be read: the computer is away", func(g *gitCheckout) { g.fail = errors.New("the computer is away") }},
	{"no checkout any more", "no Git checkout", func(g *gitCheckout) { g.unmake() }},
}

func (g *gitCheckout) remove(name string) {
	g.t.Helper()
	if err := os.Remove(filepath.Join(g.dir, name)); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitCheckout) unmake() {
	g.t.Helper()
	if err := os.Rename(filepath.Join(g.dir, ".git"), filepath.Join(g.t.TempDir(), "git")); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitCheckout) files() string {
	out := ""
	entries, _ := os.ReadDir(g.dir)
	for _, e := range entries {
		if raw, err := os.ReadFile(filepath.Join(g.dir, e.Name())); err == nil {
			out += e.Name() + "=" + string(raw)
		}
	}
	return out
}

func TestAPassCountsOnlyWhenTheCodeStoodStill(t *testing.T) {
	t.Setenv("GIT_CEILING_DIRECTORIES", os.TempDir())
	for _, seats := range []bool{false, true} {
		name := "one reviewer"
		roles := []string{"@review"}
		if seats {
			name, roles = "two seats", []string{"@review", "@qa"}
		}
		for _, tc := range checkoutFaults {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				g := newGitCheckout(t)
				p, receipt := reviewOf(t, g, seats)
				store := newTestCASStore(p)
				if seats { // spoiled after the first seat passed: the last one decides the round
					if _, _, err := submit(g, store, receipt("@review", "pass")); err != nil {
						t.Fatal(err)
					}
				}
				tc.spoil(g)
				before := g.files()
				last := roles[len(roles)-1]
				got, decision, err := submit(g, store, receipt(last, "pass"))
				if err != nil {
					t.Fatal(err)
				}
				if got.Current != 1 || got.State != assistantwire.RolePipelineNeedsUser || !decision.Withheld || decision.Accepted || got.HandoffPending {
					t.Fatalf("the pipeline went on: stage %d %s, %+v", got.Current, got.State, decision)
				}
				a := got.Attempts[len(got.Attempts)-1]
				if a.Accepted || string(a.Role) != last || a.Summary != last+" read every line" || len(a.Findings) != 1 || !strings.Contains(a.Reason, tc.want) {
					t.Fatalf("the opinion on record: %+v", a)
				}
				why := withheldWhy(got)
				got.RetiredSeats = nil // released before anybody is told
				if !passWithheld(got) || !mayHandOver(got) || !strings.Contains(why, tc.want) || !strings.Contains(why, last) || !strings.Contains(why, "a nit in work.txt") {
					t.Fatalf("the supervisor is told %q", why)
				}
				if g.files() != before {
					t.Fatal("the author's files were touched")
				}
				// The same receipt again, and one that comes once everything is clean: neither moves the pipeline.
				reads, revision := g.reads, got.Revision
				g.fail = nil
				if _, _, err := submit(g, store, receipt(last, "pass")); err == nil {
					t.Fatal("a repeated pass was taken")
				}
				if now, _ := store.load(); now.Revision != revision || now.Current != 1 || g.reads != reads {
					t.Fatalf("a repeated pass left a trace: %+v, %d reads", now, g.reads-reads)
				}
				// Nor once the supervisor has the stage, which is running again by its state.
				handed, _ := store.load()
				handed.State, handed.HandedOffToSupervisor, handed.Supervisor = assistantwire.RolePipelineRunning, true, "s_sup"
				if handed, err = store.save(handed, handed.Revision, time.Now()); err != nil {
					t.Fatal(err)
				}
				if _, _, err := submit(g, store, receipt(last, "pass")); err == nil {
					t.Fatal("a repeated pass was taken from the supervisor's stage")
				}
				if now, _ := store.load(); now.Revision != handed.Revision || now.Current != 1 {
					t.Fatalf("a repeated pass moved the supervisor's stage: %+v", now)
				}
			})
		}
	}
}

// What was left in the checkout before the review, and untracked files that appear during it, take nothing from a pass.
// Whoever hands it in and the supervisor read of them by name.
func TestFilesLeftInTheCheckoutAreNamedAndStopNothing(t *testing.T) {
	leave := func(g *gitCheckout) { g.write("scratch.txt", "left behind\n") }
	for _, tc := range []struct {
		name           string
		before, during func(g *gitCheckout)
		note           []string
	}{
		{name: "clean"},
		{name: "untracked before", before: leave, note: []string{"?? scratch.txt"}},
		{name: "changed before", before: func(g *gitCheckout) { g.write("work.txt", "not done\n") }, note: []string{".M work.txt"}},
		{name: "staged before", before: func(g *gitCheckout) { g.write("work.txt", "not done\n"); g.git("add", "work.txt") }, note: []string{"M. work.txt"}},
		{name: "deleted before", before: func(g *gitCheckout) { g.remove("work.txt") }, note: []string{".D work.txt"}},
		{name: "untracked during", during: leave, note: []string{"?? scratch.txt"}},
		{name: "untracked gone", before: leave, during: func(g *gitCheckout) { g.remove("scratch.txt") }},
		{name: "both", before: func(g *gitCheckout) { g.write("work.txt", "not done\n") }, during: leave, note: []string{".M work.txt", "?? scratch.txt"}},
	} {
		for _, seats := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/seats=%t", tc.name, seats), func(t *testing.T) {
				g := newGitCheckout(t)
				roles := []string{"@review"}
				if seats {
					roles = append(roles, "@qa")
				}
				if tc.before != nil {
					tc.before(g)
				}
				p, receipt := reviewOf(t, g, seats)
				if tc.during != nil {
					tc.during(g)
				}
				store, held := newTestCASStore(p), g.files()
				for i, role := range roles {
					got, decision, err := submit(g, store, receipt(role, "pass"))
					if err != nil || !decision.Accepted || decision.Withheld || (i == len(roles)-1) != (got.Current == 2) {
						t.Fatalf("%s: %+v at %d, %v", role, decision, got.Current, err)
					}
					a := got.Attempts[len(got.Attempts)-1]
					if !a.Accepted || a.CheckoutNote != decision.CheckoutNote || len(tc.note) == 0 && a.CheckoutNote != "" {
						t.Fatalf("on record %+v, decided %+v", a, decision)
					}
					told := OutcomeFor(decision, a.Role).Note
					detail := technicalDetail(got, assistantwire.RolePipelineEffectiveStateRunning, TaskFacts{})
					for _, want := range tc.note {
						if !strings.Contains(a.CheckoutNote, want) || !strings.Contains(told, want) || !strings.Contains(detail, want) {
							t.Errorf("%s is not named: %q, %q, %q", want, a.CheckoutNote, told, detail)
						}
					}
				}
				if g.reads != len(roles) || g.files() != held {
					t.Fatalf("%d passes read the checkout %d times, and it holds %q", len(roles), g.reads, g.files())
				}
			})
		}
	}
}

// A tracked file that was changed when the review began has to stay as it was: put back is a change too.
func TestUndoingAnEarlierChangeIsAChange(t *testing.T) {
	for _, many := range []int{1, checkoutTrackedMost + 5} { // also past what is kept one by one
		g := newGitCheckout(t)
		name := func(i int) string { return fmt.Sprintf("f%04d.txt", i) }
		for i := range many {
			g.write(name(i), "one\n")
		}
		g.commit("all of it")
		for i := range many {
			g.write(name(i), "not done\n")
		}
		p, receipt := reviewOf(t, g, false)
		if n := len(p.ReviewStart.Tracked); n > checkoutTrackedMost+1 {
			t.Fatalf("%d files kept one by one", n)
		}
		g.git("checkout", "--", name(many-1))
		got, decision, err := submit(g, newTestCASStore(p), receipt("@review", "pass"))
		if err != nil || !decision.Withheld || got.Current != 1 || !strings.Contains(decision.Reason, "changed during the review") || !strings.Contains(decision.Reason, "no longer ") {
			t.Fatalf("%d files: %+v, %v", many, decision, err)
		}
	}
}

// The same directory can come to belong to another checkout, at the very same commit.
func TestAPassForAnotherCheckoutDoesNotCount(t *testing.T) {
	outer := newGitCheckout(t)
	g := &gitCheckout{t: t, dir: filepath.Join(outer.dir, "inner")}
	if err := os.Mkdir(g.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p, receipt := reviewOf(t, g, false)
	g.git("clone", "-q", outer.dir, g.dir)
	if _, decision, err := submit(g, newTestCASStore(p), receipt("@review", "pass")); err != nil || !decision.Withheld || !strings.Contains(decision.Reason, "another checkout") {
		t.Fatalf("%+v, %v", decision, err)
	}
}

// Without a reading from its beginning, as for a review started before one was kept, only the commit is checked.
func TestAReviewWithNoBeginningOnRecordIsHeldToItsCommit(t *testing.T) {
	for name, forget := range map[string]func(p *assistantwire.RolePipeline){
		"never read": func(p *assistantwire.RolePipeline) { p.ReviewStart = nil },
		"unreadable": func(p *assistantwire.RolePipeline) {
			p.ReviewStart = &assistantwire.RolePipelineCheckout{StageIndex: 1, Round: 1, Fault: "away"}
		},
		"another round": func(p *assistantwire.RolePipeline) { p.ReviewStart.Round = 7 },
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitCheckout(t)
			p, receipt := reviewOf(t, g, false)
			forget(p)
			moved := Clone(p)
			g.write("work.txt", "whose change is this\n")
			got, decision, err := submit(g, newTestCASStore(p), receipt("@review", "pass"))
			if err != nil || got.Current != 2 || !strings.Contains(decision.CheckoutNote, "not on record") || !strings.Contains(decision.CheckoutNote, ".M work.txt") {
				t.Fatalf("%+v, %v", decision, err)
			}
			g.commit("one more")
			if _, decision, err = submit(g, newTestCASStore(moved), receipt("@review", "pass")); err != nil || !decision.Withheld || !strings.Contains(decision.Reason, "not at") {
				t.Fatalf("another commit: %+v, %v", decision, err)
			}
		})
	}
}

// A review that asks for changes is held to no checkout, and goes back to its author, on the same computer and checkout.
func TestChangesGoBackToTheAuthorWhateverTheCheckoutHolds(t *testing.T) {
	for _, seats := range []bool{false, true} {
		g := newGitCheckout(t)
		p, receipt := reviewOf(t, g, seats)
		store := newTestCASStore(p)
		g.write("work.txt", "edited by a reviewer\n")
		if seats { // one seat's pass does not count, the other one's changes do
			if got, decision, err := submit(g, store, receipt("@qa", "pass")); err != nil || !decision.Withheld || !decision.Waiting || got.State != assistantwire.RolePipelineRunning {
				t.Fatalf("%+v, %v", decision, err)
			}
		}
		got, decision, err := submit(g, store, receipt("@review", "changes"))
		if err != nil || !decision.Rework || got.Current != 0 || got.State != assistantwire.RolePipelineStateRework {
			t.Fatalf("%+v at %d, %v", decision, got.Current, err)
		}
		writer, ok := latestWriter(got)
		if !ok || writer.SessionID != "s_dev" || writer.MachineID != "box" || writer.Cwd != g.dir {
			t.Fatalf("the rework goes to %+v", writer)
		}
	}
}

// A receipt of a review that is over by the time its checkout was read moves nothing.
func TestAPassThatComesTooLateMovesNothing(t *testing.T) {
	g := newGitCheckout(t)
	p, receipt := reviewOf(t, g, false)
	store := newTestCASStore(p)
	g.onRead = func() { // the owner sends it back while the checkout is being read
		g.onRead = nil
		cur, _ := store.load()
		cur.ReworkRounds, cur.Current, cur.State = cur.ReworkRounds+1, 0, assistantwire.RolePipelineStateRework
		if _, err := store.save(cur, cur.Revision, time.Now()); err != nil {
			t.Error(err)
		}
	}
	if _, _, err := submit(g, store, receipt("@review", "pass")); err == nil {
		t.Fatal("a late pass was taken")
	}
	if got, _ := store.load(); got.Current != 0 || got.State != assistantwire.RolePipelineStateRework || got.ReworkRounds != 1 {
		t.Fatalf("a late pass moved the pipeline: stage %d, %s", got.Current, got.State)
	}
}

// A review that began on a dirty checkout passes and says so; one that was reviewed again answers for its own beginning.
func TestAReviewThatBeganOnADirtyCheckoutPassesWithANote(t *testing.T) {
	g := newGitCheckout(t)
	g.write("scratch.txt", "the author is not done\n")
	p, receipt := reviewOf(t, g, false)
	store := newTestCASStore(p)
	g.write("work.txt", "edited by a reviewer\n")
	got, decision, err := submit(g, store, receipt("@review", "pass"))
	if err != nil || !decision.Withheld || !strings.Contains(decision.Reason, "(.M work.txt)") {
		t.Fatalf("%+v, %v", decision, err)
	}
	again := Clone(got)
	again.State, again.ReviewStart = assistantwire.RolePipelineRunning, readCheckout(t.Context(), g, got, time.Now().Add(time.Second))
	if again, err = store.save(again, again.Revision, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, decision, err = submit(g, store, receipt("@review", "pass")); err != nil || got.Current != 2 ||
		!strings.Contains(decision.CheckoutNote, ".M work.txt") || !strings.Contains(decision.CheckoutNote, "?? scratch.txt") {
		t.Fatalf("a new review: %+v, %v", decision, err)
	}
}

// The supervisor always has a way on: its own pass stops only at another commit, which changes nothing and may be tried
// again. What it could not check is on record.
func TestOnlyAnotherCommitStopsASupervisorsPass(t *testing.T) {
	t.Setenv("GIT_CEILING_DIRECTORIES", os.TempDir())
	for _, tc := range []struct {
		name, note string
		then       func(h *gitSupervisorHost)
	}{
		{"changed during the review", ".M work.txt", nil},
		{"unreadable", "not verified, the checkout could not be read: timed out", func(h *gitSupervisorHost) { h.g.fail = errors.New("timed out") }},
		{"the computer is away", "not verified", func(h *gitSupervisorHost) { h.g.fail, h.unlisted = errors.New("away"), true }},
		{"the directory is gone", "not verified", func(h *gitSupervisorHost) {
			if err := os.RemoveAll(h.g.dir); err != nil {
				h.g.t.Fatal(err)
			}
		}},
		{"no checkout any more", "no Git checkout", func(h *gitSupervisorHost) { h.g.unmake() }},
	} {
		for _, seats := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/seats=%t", tc.name, seats), func(t *testing.T) {
				g := newGitCheckout(t)
				p, receipt := reviewOf(t, g, seats)
				h := &gitSupervisorHost{supervisorHost: &supervisorHost{testCASStore: newTestCASStore(p)}, g: g}
				reviewed := g.head()
				g.write("work.txt", "edited by a reviewer\n")
				roles := []string{"@review"}
				if seats {
					roles = append(roles, "@qa")
				}
				for _, role := range roles {
					if _, decision, err := submit(g, h.testCASStore, receipt(role, "pass")); err != nil || !decision.Withheld {
						t.Fatalf("%+v, %v", decision, err)
					}
				}
				in := &assistantwire.RolePipelineStageResult{StageIndex: 1, Round: 1, Verdict: "pass", Reviewed: "looked myself", Head: reviewed}
				settle := func() (string, error) {
					return SupervisorResult(t.Context(), h, "t1", "s_sup", in, func() bool { return true }, time.Now())
				}
				g.git("stash", "-q")
				g.write("work.txt", "more\n")
				g.commit("one more")
				before, _ := json.Marshal(h.doc(t))
				if _, err := settle(); err == nil || !strings.Contains(err.Error(), "not at "+reviewed) {
					t.Fatalf("at another commit: %v", err)
				}
				if after, _ := json.Marshal(h.doc(t)); string(after) != string(before) {
					t.Fatal("a refused result changed the pipeline")
				}
				g.git("reset", "-q", "--hard", reviewed)
				g.git("stash", "pop", "-q")
				if tc.then != nil {
					tc.then(h)
				}
				told, err := settle()
				got := h.doc(t)
				if err != nil || got.Current != 2 {
					t.Fatalf("at stage %d: %v", got.Current, err)
				}
				if a := got.Attempts[len(got.Attempts)-1]; !a.Accepted || a.Supervisor != "s_sup" || !strings.Contains(a.CheckoutNote, tc.note) || !strings.Contains(told, tc.note) {
					t.Fatalf("on record %+v, told %q", a, told)
				}
			})
		}
	}
}

type gitSupervisorHost struct {
	*supervisorHost
	g *gitCheckout
}

type gitSupervisorDelivery struct {
	supervisorDelivery
	g *gitCheckout
}

func (d gitSupervisorDelivery) Call(ctx context.Context, machine, method string, params, out any) error {
	return d.g.Call(ctx, machine, method, params, out)
}
func (h *gitSupervisorHost) Delivery(string) DeliveryHost {
	return gitSupervisorDelivery{supervisorDelivery{h: h.supervisorHost}, h.g}
}

// Without a commit made before it on a checkout of ours, a review vouches for no checkout, and none is read.
func TestAReviewOfNoCheckoutReadsNone(t *testing.T) {
	g := newGitCheckout(t)
	report, _ := reviewOf(t, g, false)
	report.Stages[0].Contract = assistantwire.RolePipelineStageContract{Artifact: true}
	personal, _ := reviewOf(t, g, false)
	personal.Attempts[0].PersonalSession = "elsewhere"
	for name, p := range map[string]*assistantwire.RolePipeline{"a report": report, "a personal Agent's commit": personal} {
		if judgesCheckout(p) {
			t.Errorf("%s asks for a checkout", name)
		}
	}
	lost, receipt := reviewOf(t, g, false)
	lost.Attempts, lost.StageHeads = nil, nil
	if got, decision, err := submit(g, newTestCASStore(lost), receipt("@review", "pass")); err != nil || !decision.Withheld || got.Current != 1 {
		t.Errorf("a review whose commit is not on record: %+v, %v", decision, err)
	}
}
