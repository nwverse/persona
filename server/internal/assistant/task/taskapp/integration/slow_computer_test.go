package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	never     = time.Duration(-1)
	checkTime = 10 * time.Second // what a check of a Start card may take in all
	aBitMore  = 3 * time.Second  // for the test machine
)

// slowBox is the plan's computer: each question is answered after a while, or never.
type slowBox struct {
	*permTestHub
	mu     sync.Mutex
	after  func(method string) time.Duration
	models []proto.AgentModel // what launchers.models answers
	repo   string             // the repository that every folder is in ("": none)
	asked  []string           // "<method> <launcher>" of every question to it, in order
	since  time.Time          // of the last change of answers
	times  []string           // asked, each with when it came
	open   int                // questions on their way
	change chan struct{}      // closed when the answers change: what was never answered fails then

	restarted func() *assistant.Service // an assistant that knows nothing yet of any computer
}

func (h *slowBox) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Device != "box" || p.Method == w.DeviceSessionStart || p.Method == w.DeviceSessionGet {
		return h.permTestHub.DeviceCall(ctx, p)
	}
	var in struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(p.Params, &in)
	h.mu.Lock()
	h.asked = append(h.asked, strings.TrimSpace(p.Method+" "+in.Name))
	h.times = append(h.times, fmt.Sprintf("%.1fs %s", time.Since(h.since).Seconds(), h.asked[len(h.asked)-1]))
	after, list, repo, change := h.after, h.models, h.repo, h.change
	h.open++
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.open--; h.mu.Unlock() }()
	wait := time.Duration(0)
	if after != nil {
		wait = after(p.Method)
	}
	answered := time.After(wait)
	if wait == never {
		answered = nil
	} else {
		change = nil
	}
	select {
	case <-answered:
	case <-change:
		return nil, errors.New("the connection broke off")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.Method == "worktree.status" && repo != "" {
		return json.Marshal(proto.WorktreeStatus{Path: repo, Branch: "main"})
	}
	if p.Method == w.DeviceLaunchersModels {
		return json.Marshal(proto.LauncherModels{Agent: "claude", Models: list})
	}
	return h.permTestHub.DeviceCall(ctx, p)
}

// answers sets how long each question takes from now on, and forgets what was asked.
func (h *slowBox) answers(after func(method string) time.Duration, offered ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.change != nil {
		close(h.change)
	}
	h.after, h.asked, h.models, h.change = after, nil, nil, make(chan struct{})
	h.since, h.times = time.Now(), nil
	for _, id := range offered {
		h.models = append(h.models, proto.AgentModel{ID: id})
	}
}

func (h *slowBox) questions() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.asked)
}

// timeline is questions with when each came.
func (h *slowBox) timeline() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.times, ", ")
}

// quiet waits until no question is on its way.
func (h *slowBox) quiet(t *testing.T) {
	t.Helper()
	waitWorkspaceCond(t, "the questions to end", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.open == 0 })
}

func all(wait time.Duration) func(string) time.Duration {
	return func(string) time.Duration { return wait }
}

func only(method string, wait time.Duration) func(string) time.Duration {
	return func(m string) time.Duration {
		if m == method {
			return wait
		}
		return 0
	}
}

// slowCards are the kinds of Start card whose check asks the computer different things.
var slowCards = map[string]map[string]any{
	"in place, by role":   {"cwd": "/code/app", "workspace": "none", "tier": "dev"},
	"scratch, a launcher": {"workspace": "scratch", "launcher": "codex"},
	"scratch, by role":    {"workspace": "scratch", "tier": "dev"},
	"a folder to look at": {"cwd": "/code/app", "launcher": "claude"},
	"a shell wrapper":     {"cwd": "/code/app", "workspace": "none", "tier": "wrap"},
	"wrapper in scratch":  {"workspace": "scratch", "tier": "wrap"},
}

// slowCard is a plan of tasks on a computer that nothing is known of yet, as after a restart of the assistant.
func slowCard(t *testing.T, tasks ...map[string]any) (*slowBox, *assistant.Service, string) {
	t.Helper()
	h := &slowBox{permTestHub: newPermTestHub(proto.Launcher{Name: "claude", Agent: "claude"}, proto.Launcher{Name: "codex", Agent: "codex"}, proto.Launcher{Name: "cc-wrap", Source: "zshrc"})}
	h.devices[1].Engine = proto.EngineHerdr
	h.answers(nil, "opus", "gpt-6")
	svc, database := setupPermService(t, h)
	put := func(key string, v any) {
		if err := database.PutSetting(t.Context(), key, v); err != nil {
			t.Fatal(err)
		}
	}
	put(models.ModelProfilesKey, models.ModelProfiles{Profiles: []models.ModelProfile{{ID: "work", Name: "Work", DefaultRole: "dev",
		Tiers: map[string]models.ModelTier{"dev": {Candidates: []models.TierCandidate{{Launcher: "claude", Model: "opus"}, {Launcher: "codex", Model: "gpt-6"}}},
			"wrap": {Launcher: "cc-wrap"}}}}})
	put(models.ModelProfileStateKey, models.ModelProfileState{Active: "work"})
	rows := make([]map[string]any, len(tasks))
	for i, task := range tasks {
		rows[i] = map[string]any{"title": fmt.Sprintf("Prices %d", i), "prompt": fmt.Sprintf("Fix prices %d", i), "machine": "box", "permission": proto.ModeBypass}
		for k, v := range task {
			rows[i][k] = v
		}
	}
	id := createPlanID(t, svc, rows)
	h.restarted = func() *assistant.Service {
		fresh := newService(assistant.Options{Hub: h, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
		t.Cleanup(fresh.Close)
		return fresh
	}
	return h, h.restarted(), id
}

// cardReview is a check's answer. What an older hub does not send is read as its zero value.
type cardReview struct {
	w.PlanPermissionReview
	Unanswered []string `json:"unanswered"`
	Unsettled  bool     `json:"unsettled"`
	took       time.Duration
	code       int
}

func (r cardReview) row() string {
	if len(r.Permissions) == 0 {
		return fmt.Sprint("no row, ", r.code)
	}
	p := r.Permissions[0]
	return fmt.Sprintf("%s/%s ready=%d reason=%s cause=%s confirmable=%t", p.Launcher, p.Model, r.ReadyCount, p.Reason, p.UnverifiedCause, p.OwnerConfirmable)
}

func ask(ctx context.Context, svc *assistant.Service, path string, body map[string]any) (review cardReview) {
	data, _ := json.Marshal(body)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Persona-Role", "full")
	rec := httptest.NewRecorder()
	began := time.Now()
	svc.ServeHTTP(rec, req)
	_ = json.Unmarshal(rec.Body.Bytes(), &review)
	review.took, review.code = time.Since(began), rec.Code
	return review
}

func look(ctx context.Context, svc *assistant.Service, plan string, body map[string]any) cardReview {
	return ask(ctx, svc, "/api/v1/task-plans/"+plan+"/permission-preview", body)
}

func start(ctx context.Context, svc *assistant.Service, plan string, review cardReview) cardReview {
	body := map[string]any{"permissions": review.Permissions}
	if len(review.Permissions) == 1 && review.Permissions[0].OwnerConfirmable {
		body["confirm_unverified"] = []int{0}
	}
	return ask(ctx, svc, "/api/v1/task-plans/"+plan+"/permission-start", body)
}

// A computer that answers nothing holds a card for ten seconds, and Start for ten more. The card then says what it said
// when every wait had run out one after the other: what could be started or confirmed still can, the rest still cannot.
func TestASilentComputerHoldsACardForTenSeconds(t *testing.T) {
	for name, want := range map[string]struct {
		row  string
		code int // of Start
	}{
		"in place, by role":   {"claude/opus ready=1 reason= cause= confirmable=false", http.StatusOK},
		"scratch, a launcher": {"codex/ ready=0 reason=unverified cause=target_unresolved confirmable=false", http.StatusConflict},
		"a folder to look at": {"claude/ ready=0 reason=unverified cause=target_unresolved confirmable=false", http.StatusConflict},
		"a shell wrapper":     {"cc-wrap/ ready=0 reason=unverified cause=agent_unknown confirmable=false", http.StatusConflict},
		"scratch, by role":    {"/ ready=0 reason=unverified cause=target_unresolved confirmable=false", http.StatusConflict},
		"wrapper in scratch":  {"/ ready=0 reason=unverified cause=target_unresolved confirmable=false", http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, svc, id := slowCard(t, slowCards[name])
			h.answers(all(never))
			review := look(t.Context(), svc, id, nil)
			if review.row() != want.row || review.took > checkTime+aBitMore {
				t.Errorf("after %s: %s, want %s", review.took, review.row(), want.row)
			}
			if !slices.Equal(review.Unanswered, []string{"Box"}) {
				t.Errorf("computers named: %v", review.Unanswered)
			}
			if started := start(t.Context(), svc, id, review); started.code != want.code || started.took > checkTime+aBitMore {
				t.Errorf("Start after %s: %d, want %d", started.took, started.code, want.code)
			}
		})
	}
}

// A computer that takes four seconds for each answer is asked the independent ones at once, and none twice.
func TestAComputerThatAnswersSlowly(t *testing.T) {
	for name, task := range slowCards {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, svc, id := slowCard(t, task)
			h.answers(nil, "opus", "gpt-6")
			healthy := look(t.Context(), svc, id, nil)
			h, svc, id = slowCard(t, task)
			h.answers(all(4*time.Second), "opus", "gpt-6")
			review := look(t.Context(), svc, id, nil)
			if review.row() != healthy.row() || review.took > checkTime || len(review.Unanswered) > 0 {
				t.Errorf("after %s: %s, unanswered %v; a fast computer's card: %s; asked %s", review.took, review.row(), review.Unanswered, healthy.row(), h.timeline())
			}
			asked := h.questions()
			if slices.Sort(asked); len(slices.Compact(slices.Clone(asked))) != len(asked) {
				t.Errorf("asked twice: %v", asked)
			}
			if started := start(t.Context(), svc, id, review); started.code != http.StatusOK || started.took > checkTime {
				t.Errorf("Start after %s: %d; asked %s", started.took, started.code, h.timeline())
			}
		})
	}
}

// A computer that breaks off half way is asked again only what it did not answer. An answer that came after the card had
// given up counts too.
func TestRetryAsksOnlyWhatIsMissing(t *testing.T) {
	t.Run("breaks off", func(t *testing.T) {
		t.Parallel()
		h, svc, id := slowCard(t, slowCards["wrapper in scratch"])
		h.answers(only(w.DeviceLaunchersList, never))
		if review := look(t.Context(), svc, id, nil); review.ReadyCount != 0 || review.Permissions[0].OwnerConfirmable || !slices.Equal(review.Unanswered, []string{"Box"}) {
			t.Fatalf("%s, unanswered %v", review.row(), review.Unanswered)
		}
		h.answers(nil)
		h.quiet(t)
		review := look(t.Context(), svc, id, nil)
		if !review.Permissions[0].OwnerConfirmable || len(review.Unanswered) > 0 || !slices.Equal(h.questions(), []string{w.DeviceLaunchersList}) {
			t.Errorf("%s, unanswered %v, asked %v", review.row(), review.Unanswered, h.questions())
		}
	})
	t.Run("answers late", func(t *testing.T) {
		t.Parallel()
		h, svc, id := slowCard(t, slowCards["a shell wrapper"])
		h.answers(only(w.DeviceLaunchersList, 12*time.Second))
		if review := look(t.Context(), svc, id, nil); review.Permissions[0].OwnerConfirmable {
			t.Fatal(review.row())
		}
		review := look(t.Context(), svc, id, nil) // it comes two seconds into this one
		if !review.Permissions[0].OwnerConfirmable || review.took > 2*aBitMore || !slices.Equal(h.questions(), []string{w.DeviceLaunchersList}) {
			t.Errorf("after %s: %s, asked %v", review.took, review.row(), h.questions())
		}
	})
}

// Leaving the page ends its check: nothing more is asked. Coming back waits for what is still under way.
func TestLeavingTheCardAndComingBack(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["scratch, a launcher"], map[string]any{"cwd": "/code/app", "workspace": "none", "tier": "dev"})
	h.answers(all(3*time.Second), "opus", "gpt-6")
	page, leave := context.WithTimeout(t.Context(), time.Second)
	defer leave()
	if left := look(page, svc, id, nil); left.took > 2*time.Second {
		t.Errorf("the page was held for %s", left.took)
	}
	atLeaving := h.questions()
	h.quiet(t) // with nobody there, what was asked is answered and nothing more is asked
	before := h.questions()
	if !slices.Equal(before, atLeaving) {
		t.Errorf("asked %v when the page left, then %v", atLeaving, before[len(atLeaving):])
	}
	review := look(t.Context(), svc, id, nil)
	if asked := h.questions(); review.ReadyCount != 2 || review.took > checkTime || slices.ContainsFunc(asked[len(before):], func(q string) bool { return slices.Contains(before, q) }) {
		t.Errorf("back after %s: %s, asked first %v, then %v", review.took, review.row(), before, asked[len(before):])
	}
}

// Two pages with the same card share one check. One of them leaving does not end it for the other.
func TestTwoPagesShareACheck(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["wrapper in scratch"])
	h.answers(all(3 * time.Second))
	page, leave := context.WithTimeout(t.Context(), time.Second)
	defer leave()
	var pages sync.WaitGroup
	reviews := make([]cardReview, 3)
	for i, ctx := range []context.Context{page, t.Context(), t.Context()} {
		pages.Go(func() { reviews[i] = look(ctx, svc, id, nil) })
		waitWorkspaceCond(t, "the first question", func() bool { return len(h.questions()) > 0 })
	}
	pages.Wait()
	for _, review := range reviews[1:] {
		if !review.Permissions[0].OwnerConfirmable || review.took > checkTime {
			t.Errorf("after %s: %s", review.took, review.row())
		}
	}
	asked := h.questions()
	if slices.Sort(asked); len(slices.Compact(slices.Clone(asked))) != len(asked) {
		t.Errorf("asked twice: %v", asked)
	}
}

// Several tasks on one slow computer are checked side by side.
func TestSeveralTasksOnASlowComputer(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["scratch, a launcher"], slowCards["scratch, a launcher"], slowCards["scratch, a launcher"], slowCards["scratch, a launcher"])
	h.answers(all(3 * time.Second))
	if review := look(t.Context(), svc, id, nil); review.ReadyCount != 4 || review.took > checkTime || len(review.Unanswered) > 0 {
		t.Errorf("after %s: %d ready, unanswered %v", review.took, review.ReadyCount, review.Unanswered)
	}
}

// A card does not wait long for the models that the computer offers. When they come and the role's model is not among
// them, the settled card names the launcher that will start instead, so Start is not refused.
func TestACardSettlesWhenTheModelsCome(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["in place, by role"])
	h.answers(only(w.DeviceLaunchersModels, 5*time.Second), "haiku", "gpt-6")
	first := look(t.Context(), svc, id, nil)
	if first.took > aBitMore+time.Second || !first.Unsettled || len(first.Unanswered) > 0 || first.Permissions[0].Launcher != "claude" {
		t.Errorf("after %s: %s, unsettled %t, unanswered %v", first.took, first.row(), first.Unsettled, first.Unanswered)
	}
	settled := look(t.Context(), svc, id, map[string]any{"settle": true})
	if settled.took > checkTime || settled.Unsettled || settled.Permissions[0].Launcher != "codex" || settled.ReadyCount != 1 {
		t.Errorf("settled after %s: %s, unsettled %t", settled.took, settled.row(), settled.Unsettled)
	}
	if started := start(t.Context(), svc, id, settled); started.code != http.StatusOK {
		t.Fatalf("Start: %d", started.code)
	}
	waitWorkspaceCond(t, "the start", func() bool { return len(h.startedList()) == 1 })
	if got := h.startedList()[0]; got["launcher"] != "codex" {
		t.Errorf("started %v", got)
	}
}

// What really starts still waits for the models: a computer that says only then that it has no such model never starts
// another launcher than the one on the card.
func TestADispatchStillWaitsForTheModels(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["in place, by role"])
	h.answers(only(w.DeviceLaunchersModels, never), "haiku", "gpt-6")
	review := look(t.Context(), svc, id, nil)
	if started := start(t.Context(), svc, id, review); started.code != http.StatusOK || started.took > checkTime+aBitMore {
		t.Fatalf("Start after %s: %d", started.took, started.code)
	}
	h.answers(only(w.DeviceLaunchersModels, time.Second), "haiku", "gpt-6")
	var todo struct {
		Todos []struct {
			StartError string `json:"start_error"`
		} `json:"todos"`
	}
	for end := time.Now().Add(time.Minute); time.Now().Before(end) && len(h.startedList()) == 0; <-time.After(200 * time.Millisecond) {
		if _ = json.Unmarshal(permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK), &todo); len(todo.Todos) == 1 && todo.Todos[0].StartError != "" {
			break
		}
	}
	if len(h.startedList()) > 0 || len(todo.Todos) != 1 || todo.Todos[0].StartError == "" {
		t.Errorf("the card said claude: started %v, the task says %+v", h.startedList(), todo.Todos)
	}
}

// A computer that says everything but its models does not make Start fail: what else there is to settle has its time.
func TestStartGoesOnWithoutTheModels(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["scratch, by role"], slowCards["in place, by role"])
	h.answers(only(w.DeviceLaunchersModels, never))
	review := look(t.Context(), svc, id, nil)
	if review.ReadyCount != 2 || review.took > aBitMore+time.Second || len(review.Unanswered) > 0 {
		t.Errorf("after %s: %s, unanswered %v", review.took, review.row(), review.Unanswered)
	}
	if started := start(t.Context(), svc, id, review); started.code != http.StatusOK || started.took > checkTime {
		t.Errorf("Start after %s: %d", started.took, started.code)
	}
}

// What was answered serves only the same card with the same choices and settings.
func TestAChangeStartsAfresh(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["scratch, a launcher"])
	prepared := func(body map[string]any) bool {
		h.answers(nil, "opus", "gpt-6")
		look(t.Context(), svc, id, body)
		return slices.Contains(h.questions(), nodeproto.MethodWorkspaceScratchPrepare)
	}
	if !prepared(nil) || prepared(nil) {
		t.Fatal("the folder is asked for once")
	}
	edit := map[string]any{"tasks": []map[string]any{{"permission": proto.ModeDefault}}}
	if !prepared(edit) || prepared(edit) || prepared(nil) {
		t.Error("another permission on the card is another check")
	}
	permHTTP(t, svc, http.MethodPut, "/api/v1/assistant", map[string]any{"default_permission_mode": "acceptEdits"}, "", http.StatusOK)
	if !prepared(nil) {
		t.Error("the default permission changed")
	}
}

// A folder that becomes a repository after the card was looked at is one for Start as well, once the ten seconds are over
// for which an answer about a folder is kept anywhere: the task would run in another workspace than the card says.
func TestStartSeesThatAFolderBecameARepository(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["a folder to look at"])
	before := look(t.Context(), svc, id, nil)
	if before.ReadyCount != 1 {
		t.Fatal(before.row())
	}
	h.mu.Lock()
	h.repo = "/code/app"
	h.mu.Unlock()
	<-time.After(platform.AnswerTTL)
	if started := start(t.Context(), svc, id, before); started.code != http.StatusConflict {
		t.Errorf("Start with the old card: %d; asked %s", started.code, h.timeline())
	}
	if after := look(t.Context(), svc, id, nil); after.ReadyCount != 1 || after.Permissions[0].Revision == before.Permissions[0].Revision {
		t.Errorf("the card still says the old folder: %s", after.row())
	}
}

// Start with nothing kept of its card, and a computer that needs seven seconds to say what the task's folder is. Start asks
// for the same thing also for its own use, and that must not cut the check's question short.
func TestStartWaitsForASlowFolder(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["a folder to look at"])
	review := look(t.Context(), svc, id, nil)
	if review.ReadyCount != 1 {
		t.Fatal(review.row())
	}
	h.answers(only("worktree.status", 7*time.Second), "opus", "gpt-6")
	if started := start(t.Context(), h.restarted(), id, review); started.code != http.StatusOK || started.took > checkTime {
		t.Errorf("Start after %s: %d; asked %s", started.took, started.code, h.timeline())
	}
}

// A task in place starts without anything known of its folder. Its computer is late with the launchers, but says at once
// which repository the folder is in: the started task has it, as it had when Start waited for each question. A pipeline
// gives a later writing stage a worktree of its own only then.
func TestATaskInPlaceKeepsItsRepository(t *testing.T) {
	t.Parallel()
	h, svc, id := slowCard(t, slowCards["in place, by role"], slowCards["in place, by role"])
	h.answers(only(w.DeviceLaunchersList, never))
	h.mu.Lock()
	h.repo = "/code/app"
	h.mu.Unlock()
	review := look(t.Context(), svc, id, nil)
	if review.ReadyCount != 2 || !slices.Equal(review.Unanswered, []string{"Box"}) {
		t.Fatalf("%s, unanswered %v", review.row(), review.Unanswered)
	}
	if started := start(t.Context(), svc, id, review); started.code != http.StatusOK || started.took > checkTime+aBitMore {
		t.Fatalf("Start after %s: %d; asked %s", started.took, started.code, h.timeline())
	}
	var stored struct{ Plan assistant.TaskPlan }
	if err := json.Unmarshal(permHTTP(t, svc, http.MethodGet, "/api/v1/task-plans/"+id, nil, "", http.StatusOK), &stored); err != nil {
		t.Fatal(err)
	}
	for i, task := range stored.Plan.Tasks {
		if task.Repo != "/code/app" {
			t.Errorf("task %d runs in repository %q; asked %s", i, task.Repo, h.timeline())
		}
	}
	if len(stored.Plan.Tasks) != 2 {
		t.Errorf("%d tasks", len(stored.Plan.Tasks))
	}
}
