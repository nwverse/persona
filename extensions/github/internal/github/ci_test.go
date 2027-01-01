package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

// fakeCI is GitHub for CI notifications on made-up data: example-org/example-repo (default branch main), my open PR
// #5 from feat/x, runs per branch, branches that exist.
type fakeCI struct {
	mu            sync.Mutex
	notifications []map[string]any
	runs          map[string]string // branch -> workflow_runs JSON
	checkSuites   map[int64]string  // suite id -> check_runs JSON ("ERROR" returns 500)
	annotations   map[int64]string  // check_run id -> annotations JSON
	branches      map[string]bool
	prMerged      bool
	changes       int // notifications added: their Last-Modified; If-Modified-Since with it answers 304
	notModified   int // polls answered 304
}

// lastModified is the Last-Modified of the notifications as they are now.
func (f *fakeCI) lastModified() string {
	return time.Date(2026, 1, 1, 0, 0, f.changes, 0, time.UTC).Format(http.TimeFormat)
}

func (f *fakeCI) note(id, title string, repo string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes++
	f.notifications = append(f.notifications, map[string]any{"id": id, "reason": "ci_activity", "updated_at": time.Now().UTC().Format(time.RFC3339),
		"subject":    map[string]any{"title": title, "url": nil, "type": "CheckSuite"},
		"repository": map[string]string{"full_name": repo, "html_url": "https://github.com/" + repo}})
}

// noteAt adds a notification updated at a given time; GitHub lists them newest first, so add the newest first.
func (f *fakeCI) noteAt(id, title, repo string, at time.Time) {
	f.note(id, title, repo)
	f.mu.Lock()
	f.notifications[len(f.notifications)-1]["updated_at"] = at.UTC().Format(time.RFC3339)
	f.mu.Unlock()
}

func (f *fakeCI) server(t *testing.T) *Connector {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p := r.URL.Path
		switch {
		case p == "/user":
			w.Write([]byte(`{"login":"me"}`))
		case p == "/notifications":
			if r.Header.Get("If-Modified-Since") == f.lastModified() {
				f.notModified++
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Last-Modified", f.lastModified())
			json.NewEncoder(w).Encode(f.notifications)
		case p == "/repos/example-org/example-repo":
			w.Write([]byte(`{"default_branch":"main"}`))
		case p == "/repos/example-org/example-repo/pulls" && r.URL.Query().Get("head") == "example-org:feat/x":
			w.Write([]byte(`[{"number":5,"user":{"login":"me"}}]`))
		case p == "/repos/example-org/example-repo/pulls":
			w.Write([]byte(`[]`))
		case p == "/repos/example-org/example-repo/pulls/5":
			if f.prMerged {
				w.Write([]byte(`{"state":"closed","merged":true}`))
			} else {
				w.Write([]byte(`{"state":"open","merged":false}`))
			}
		case p == "/repos/example-org/example-repo/actions/runs":
			runs := f.runs[r.URL.Query().Get("branch")]
			if runs == "" {
				runs = "[]"
			}
			w.Write([]byte(`{"workflow_runs":` + runs + `}`))
		case strings.HasPrefix(p, "/repos/example-org/example-repo/check-suites/") && strings.HasSuffix(p, "/check-runs"):
			mid := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/example-org/example-repo/check-suites/"), "/check-runs")
			if f.checkSuites != nil {
				for id, body := range f.checkSuites {
					if mid == ciJSONInt64(id) {
						if body == "ERROR" {
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
						w.Write([]byte(`{"check_runs":` + body + `}`))
						return
					}
				}
			}
			w.Write([]byte(`{"check_runs":[]}`))
		case strings.HasPrefix(p, "/repos/example-org/example-repo/check-runs/") && strings.HasSuffix(p, "/annotations"):
			mid := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/example-org/example-repo/check-runs/"), "/annotations")
			if f.annotations != nil {
				for id, body := range f.annotations {
					if mid == ciJSONInt64(id) {
						w.Write([]byte(body))
						return
					}
				}
			}
			w.Write([]byte(`[]`))
		case strings.HasPrefix(p, "/repos/example-org/example-repo/branches/"):
			if f.branches[strings.TrimPrefix(p, "/repos/example-org/example-repo/branches/")] {
				w.Write([]byte(`{}`))
			} else {
				w.WriteHeader(404)
				w.Write([]byte(`{"message":"Branch not found"}`))
			}
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	c.check(context.Background())
	return c
}

// CI failures are one item per repository and branch (reruns join it), as urgent as the branch: the default
// branch's and my open PR's need me, other branches' are FYI, automation's (train/*) and muted repositories' none.
func TestCIFailuresPerBranchAndTier(t *testing.T) {
	f := &fakeCI{branches: map[string]bool{"main": true, "feat/x": true, "feat/y": true}}
	f.note("1", "CI workflow run failed for main branch", "example-org/example-repo")
	f.note("2", "CI workflow run failed for feat/x branch", "example-org/example-repo")
	f.note("3", "CI workflow run failed for feat/y branch", "example-org/example-repo")
	f.note("4", "CI workflow run, Attempt #2 failed for feat/y branch", "example-org/example-repo")
	f.note("5", "pr train/20261102-1 default workflow run failed for train/20261102-1 branch", "example-org/example-repo")
	f.note("6", "CI workflow run failed for main branch", "example-org/muted-repo")
	f.note("7", "Lint workflow run cancelled for feat/z branch", "example-org/example-repo")
	c := f.server(t)
	_ = c.SetOptions(json.RawMessage(`{"muted_repos":["example-org/muted-repo"]}`))
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := things(t, c)
	if len(got) != 3 {
		t.Fatalf("%d things: %v", len(got), keys(got))
	}
	for thread, want := range map[string][2]string{
		"ci:example-org/example-repo@main":   {"action", "规则：默认分支的 CI 失败"},
		"ci:example-org/example-repo@feat/x": {"action", "规则：你开着的 PR 的 CI 失败"},
		"ci:example-org/example-repo@feat/y": {"fyi", "规则：功能分支的 CI 失败"},
	} {
		th := got[thread]
		if string(th.Tier) != want[0] || th.Why != want[1] || th.Kind != "ci_failed" || th.CanReply || th.Title == "" {
			t.Errorf("%s: %+v", thread, th)
		}
	}
	if title := got["ci:example-org/example-repo@main"].Title; title != "example-repo · main 的 CI 失败" {
		t.Errorf("title %q does not name the repository", title)
	}
	if u := got["ci:example-org/example-repo@feat/x"].URL; u != "https://github.com/example-org/example-repo/actions?query=branch%3Afeat%2Fx" {
		t.Errorf("url %s", u)
	}
	if ctx := got["ci:example-org/example-repo@feat/x"].Context; !strings.Contains(ctx, "PR #5") {
		t.Errorf("context %s", ctx)
	}
}

// An open CI item is over when the branch is green again (every workflow's newest finished run passed), the branch is
// gone or the PR merged; a success notification has it checked at once.
func TestCIFailuresSettleThemselves(t *testing.T) {
	old := ciRecheck
	ciRecheck = 0
	t.Cleanup(func() { ciRecheck = old })
	f := &fakeCI{branches: map[string]bool{"main": true, "feat/x": true, "feat/y": true, "feat/w": true}}
	f.note("1", "CI workflow run failed for main branch", "example-org/example-repo")
	f.note("2", "CI workflow run failed for feat/x branch", "example-org/example-repo")
	f.note("3", "CI workflow run failed for feat/y branch", "example-org/example-repo")
	f.note("4", "CI workflow run failed for feat/w branch", "example-org/example-repo")
	c := f.server(t)
	c.poll(context.Background())
	f.mu.Lock()
	f.runs = map[string]string{
		// CI passes again but Lint's newest run still failed: the branch is still failing.
		"main": `[{"name":"CI","status":"completed","conclusion":"success"},{"name":"Lint","status":"completed","conclusion":"failure"}]`,
		// Every workflow's newest finished run passed (one still running, one cancelled since).
		"feat/y": `[{"name":"Lint","status":"completed","conclusion":"success"},{"name":"CI","status":"in_progress"},` +
			`{"name":"CI","status":"completed","conclusion":"cancelled"},{"name":"CI","status":"completed","conclusion":"success"},` +
			`{"name":"Lint","status":"completed","conclusion":"failure"},{"name":"CI","status":"completed","conclusion":"failure"}]`,
	}
	f.prMerged = true
	delete(f.branches, "feat/w")
	f.mu.Unlock()
	c.followUpCI(context.Background())
	got := things(t, c)
	for thread, want := range map[string]string{
		"ci:example-org/example-repo@main":   "",
		"ci:example-org/example-repo@feat/x": "GitHub：PR 已合并",
		"ci:example-org/example-repo@feat/y": "GitHub：后来成功了",
		"ci:example-org/example-repo@feat/w": "GitHub：分支已删除",
	} {
		th := got[thread]
		if want == "" && th.Done != "" || want != "" && (th.Done != connector.DoneRead || th.Why != want) {
			t.Errorf("%s: done %q why %q, want %q", thread, th.Done, th.Why, want)
		}
	}

	// A success notification has the branch checked at once (not at the next round's recheck): over once every
	// workflow passes.
	ciRecheck = old
	f.mu.Lock()
	f.runs["main"] = `[{"name":"Lint","status":"completed","conclusion":"success"},{"name":"CI","status":"completed","conclusion":"success"},` +
		`{"name":"Lint","status":"completed","conclusion":"failure"}]`
	f.mu.Unlock()
	f.note("5", "Lint workflow run succeeded for main branch", "example-org/example-repo")
	c.inbox.fullAt = time.Time{}
	c.poll(context.Background())
	if th := things(t, c)["ci:example-org/example-repo@main"]; th.Done != connector.DoneRead || th.Why != "GitHub：后来成功了" {
		t.Errorf("success notification: %+v", th)
	}
}

// A branch failing for hours (#1527): its many unread notifications, read again after a restart a few per poll, leave
// the thing at the newest failure (not the oldest read); failed runs GitHub sent no notification of (another
// account's pushes) join the item once settled; a run just ended waits for its own notification.
func TestCIThingKeepsNewestFailure(t *testing.T) {
	oldDetails, oldRecheck := maxDetails, ciRecheck
	maxDetails, ciRecheck = 2, 0
	t.Cleanup(func() { maxDetails, ciRecheck = oldDetails, oldRecheck })
	base := time.Now().Add(-14 * time.Hour).Truncate(time.Second)
	f := &fakeCI{branches: map[string]bool{"main": true}}
	f.noteAt("9", "android workflow run failed for main branch", "example-org/example-repo", base.Add(2*time.Hour+1*time.Second))
	f.noteAt("8", "contracts workflow run failed for main branch", "example-org/example-repo", base.Add(2*time.Hour))
	f.noteAt("7", "kotlin workflow run failed for main branch", "example-org/example-repo", base.Add(time.Hour+48*time.Minute))
	f.noteAt("6", "contracts workflow run failed for main branch", "example-org/example-repo", base.Add(time.Hour+47*time.Minute))
	f.noteAt("5", "contracts workflow run failed for main branch", "example-org/example-repo", base.Add(time.Hour))
	f.noteAt("4", "contracts workflow run failed for main branch", "example-org/example-repo", base)
	c := f.server(t)
	const thread = "ci:example-org/example-repo@main"
	newest := base.Add(2*time.Hour + time.Second)
	for poll := range 4 {
		c.inbox.fullAt = time.Time{}
		if _, _, err := c.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		th := things(t, c)[thread]
		if !th.At.Equal(newest) || th.Last != newest.UTC().Format(time.RFC3339) || th.Preview != "android workflow run failed for main branch" {
			t.Fatalf("poll %d: the thing went back to %v (%s)", poll, th.At, th.Preview)
		}
	}

	// Later failures from another account's pushes: no notification; the follow-up finds them in the branch's runs.
	settled, fresh := time.Now().Add(-time.Hour).UTC().Truncate(time.Second), time.Now().Add(-30*time.Second).UTC().Truncate(time.Second)
	f.mu.Lock()
	f.runs = map[string]string{"main": "[" + runJSON("contracts", "completed", "failure", settled.Add(-time.Minute)) + "," +
		runJSON("android", "completed", "failure", settled) + "," + runJSON("contracts", "completed", "success", base) + "]"}
	f.mu.Unlock()
	if !c.followUpCI(context.Background()) {
		t.Fatal("a newer failed run did not move the thing")
	}
	th := things(t, c)[thread]
	if th.Done != "" || !th.At.Equal(settled) || th.Last != settled.Format(time.RFC3339) || th.Preview != "android workflow run failed for main branch" ||
		!strings.Contains(th.Context, "android workflow run failed for main branch") {
		t.Fatalf("the newer failure did not join: %+v", th)
	}

	// A run that ended moments ago waits: its notification, if it is the user's, is the same failure.
	f.mu.Lock()
	f.runs["main"] = "[" + runJSON("apple", "completed", "failure", fresh) + "," + f.runs["main"][1:]
	f.mu.Unlock()
	if c.followUpCI(context.Background()) {
		t.Fatalf("a run that just ended moved the thing: %+v", things(t, c)[thread])
	}
	// An older notification read after the fold leaves the thing where it is.
	f.noteAt("3", "contracts workflow run failed for main branch", "example-org/example-repo", settled.Add(-2*time.Minute))
	c.inbox.fullAt = time.Time{}
	c.poll(context.Background())
	if th := things(t, c)[thread]; !th.At.Equal(settled) {
		t.Fatalf("an older notification wound the thing back to %v", th.At)
	}
}

// An item due for its follow-up is checked at the next poll even when the notifications did not change (304)
// (#184): failed runs GitHub sent no notification of join it then, not at a full read ten or twenty minutes later.
func TestCIFollowUpWhileNotificationsUnchanged(t *testing.T) {
	base := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	f := &fakeCI{branches: map[string]bool{"main": true}}
	f.noteAt("1", "CI workflow run failed for main branch", "example-org/example-repo", base)
	c := f.server(t)
	const thread = "ci:example-org/example-repo@main"
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	failed := time.Now().Add(-5 * time.Minute).UTC().Truncate(time.Second)
	f.mu.Lock()
	f.runs = map[string]string{"main": "[" + runJSON("CI", "completed", "failure", failed) + "]"}
	f.mu.Unlock()
	// ciRecheck has passed since the item's last check; the last full read was moments ago.
	c.inbox.mu.Lock()
	c.inbox.ci[thread].checked = time.Now().Add(-ciRecheck)
	c.inbox.mu.Unlock()
	_, moved, err := c.poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	notModified := f.notModified
	f.mu.Unlock()
	if notModified != 1 {
		t.Fatalf("the poll was not answered 304 (%d)", notModified)
	}
	if th := things(t, c)[thread]; !moved || !th.At.Equal(failed) {
		t.Fatalf("the due follow-up waited for a full read: moved %v, at %v, want %v", moved, th.At, failed)
	}
}

// A failure too fresh to add (ciFoldAfter) keeps the branch failing but does not hide its workflow's earlier, settled
// failure (#184); a success between them still ends what that workflow offers.
func TestCIFreshFailureLeavesEarlierOne(t *testing.T) {
	old := ciRecheck
	ciRecheck = 0
	t.Cleanup(func() { ciRecheck = old })
	now := time.Now().UTC().Truncate(time.Second)
	f := &fakeCI{branches: map[string]bool{"main": true}}
	f.noteAt("1", "CI workflow run failed for main branch", "example-org/example-repo", now.Add(-2*time.Hour))
	c := f.server(t)
	const thread = "ci:example-org/example-repo@main"
	c.poll(context.Background())
	follow := func(runs ...string) connector.InboxThing {
		t.Helper()
		f.mu.Lock()
		f.runs = map[string]string{"main": "[" + strings.Join(runs, ",") + "]"}
		f.mu.Unlock()
		c.followUpCI(context.Background())
		th := things(t, c)[thread]
		if th.Done != "" {
			t.Fatalf("the branch still fails, but the item is over: %s", th.Why)
		}
		return th
	}

	contracts := now.Add(-20 * time.Minute)
	th := follow(runJSON("contracts", "completed", "failure", now.Add(-time.Minute)),
		runJSON("contracts", "completed", "failure", contracts),
		runJSON("kotlin", "completed", "failure", now.Add(-40*time.Minute)))
	if !th.At.Equal(contracts) || th.Preview != "contracts workflow run failed for main branch" {
		t.Fatalf("took %v (%s), want contracts' settled failure at %v", th.At, th.Preview, contracts)
	}

	kotlin := now.Add(-15 * time.Minute)
	th = follow(runJSON("contracts", "completed", "failure", now.Add(-time.Minute)),
		runJSON("contracts", "completed", "success", now.Add(-8*time.Minute)),
		runJSON("contracts", "completed", "failure", now.Add(-10*time.Minute)),
		runJSON("kotlin", "completed", "failure", kotlin))
	if !th.At.Equal(kotlin) || th.Preview != "kotlin workflow run failed for main branch" {
		t.Fatalf("took %v (%s), want kotlin's failure at %v: contracts' earlier one passed since", th.At, th.Preview, kotlin)
	}
}

// The options: what comes in, checked, given back with defaults; what the hub still has open under older rules or
// a muted repository is settled.
func TestInboxOptionsAndSettle(t *testing.T) {
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", nil)
	var o InboxOptions
	_ = json.Unmarshal(c.Options(), &o)
	if o.CI != CIMine || len(o.IgnoreBranches) != 1 || o.IgnoreBranches[0] != "train/*" {
		t.Fatalf("defaults %s", c.Options())
	}
	for _, bad := range []string{`{"ci":"sometimes"}`, `{"muted_repos":["../x"]}`, `{"ignore_branches":["["]}`} {
		if err := c.SetOptions(json.RawMessage(bad)); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
	if err := c.SetOptions(json.RawMessage(`{"ci":"off","muted_repos":["example-org/noisy"]}`)); err != nil {
		t.Fatal(err)
	}
	over := c.Settle(context.Background(), []string{"notification:9", "ci:example-org/example-repo@train/1", "ci:example-org/example-repo@main",
		"example-org/noisy#3", "subject:example-org/noisy@5", "example-org/example-repo#12", "subject:example-org/example-repo@6"})
	want := map[string]string{
		"notification:9":                      "GitHub 降噪：CI 失败改为按分支合并成一条",
		"ci:example-org/example-repo@train/1": "GitHub：自动分支的 CI 不提醒",
		"ci:example-org/example-repo@main":    "GitHub：CI 失败已设为不提醒",
		"example-org/noisy#3":                 "GitHub：仓库已静音",
		"subject:example-org/noisy@5":         "GitHub：仓库已静音",
	}
	if len(over) != len(want) {
		t.Fatalf("settled %v", over)
	}
	for k, v := range want {
		if over[k] != v {
			t.Errorf("%s: %q, want %q", k, over[k], v)
		}
	}
}

// People's asks need me; bots' are FYI; what the rules cannot tell is the model's.
func TestTierOfPeopleAndBots(t *testing.T) {
	alice, bot := user{Login: "alice"}, user{Login: "ci-bot[bot]", Type: "Bot"}
	for _, tc := range []struct {
		reason string
		author user
		moves  []move
		tier   string
	}{
		{"review_requested", alice, nil, "action"},
		{"review_requested", user{Login: "dependabot[bot]"}, nil, "fyi"},
		{"mention", alice, []move{{who: "bob"}}, "action"},
		{"mention", alice, []move{{who: "ci-bot[bot] (bot)", bot: true}}, "fyi"},
		{"assign", bot, nil, "action"},
		{"team_mention", alice, nil, "fyi"},
		{"author", alice, []move{{who: "bob", state: "CHANGES_REQUESTED"}}, "action"},
		{"author", alice, []move{{who: "bob", state: "APPROVED"}}, "fyi"},
		{"author", alice, []move{{who: "ci-bot[bot] (bot)", bot: true}}, "fyi"},
		{"author", alice, []move{{who: "bob"}}, ""},
	} {
		if tier, _ := tierOf(tc.reason, tc.author, tc.moves); string(tier) != tc.tier {
			t.Errorf("%s %+v: %q, want %q", tc.reason, tc.moves, tier, tc.tier)
		}
	}
}

// runJSON is one entry of a branch's workflow_runs.
func runJSON(name, status, conclusion string, at time.Time) string {
	return `{"name":"` + name + `","status":"` + status + `","conclusion":"` + conclusion + `","updated_at":"` + at.Format(time.RFC3339) + `"}`
}

func keys(m map[string]connector.InboxThing) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// An explicit empty ignore_branches list disables the built-in train/* default
// (the hub replays an owner's cleared list as []); a nil list keeps defaults.
func TestInboxOptionsEmptyIgnoreBranchesDisablesDefault(t *testing.T) {
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", nil)
	if err := c.SetOptions(json.RawMessage(`{"ignore_branches":[]}`)); err != nil {
		t.Fatal(err)
	}
	if c.options().ignoredBranch("train/foo") {
		t.Fatal("an explicit empty list must disable the default branch filter")
	}
}

func ciJSONInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Account payment/billing failures fold across branches into one ci-billing:<owner> item with 24h cooldown,
// settle legacy per-branch items on follow-up/settle, and close once Actions runs normally again.
func TestCIBillingFailuresCoalesceAndCooldown(t *testing.T) {
	oldRecheck := ciRecheck
	ciRecheck = 0
	t.Cleanup(func() { ciRecheck = oldRecheck })

	f := &fakeCI{
		branches: map[string]bool{"main": true, "feat/x": true, "feat/y": true},
		runs: map[string]string{
			"main":   `[{"name":"CI","event":"push","status":"completed","conclusion":"failure","check_suite_id":901,"updated_at":"2026-12-31T07:50:49Z"}]`,
			"feat/x": `[{"name":"CI","event":"pull_request","status":"completed","conclusion":"failure","check_suite_id":902,"updated_at":"2026-12-31T07:38:29Z"}]`,
		},
		checkSuites: map[int64]string{
			901: `[{"id":8001,"name":"verify","status":"completed","conclusion":"failure","output":{"annotations_count":1}}]`,
			902: `[{"id":8002,"name":"verify","status":"completed","conclusion":"failure","output":{"annotations_count":1}}]`,
		},
		annotations: map[int64]string{
			8001: `[{"annotation_level":"failure","message":"The job was not started because recent account payments have failed or your spending limit needs to be increased."}]`,
			8002: `[{"annotation_level":"failure","message":"The job was not started because recent account payments have failed or your spending limit needs to be increased."}]`,
		},
	}
	now := time.Now().UTC().Truncate(time.Second)
	f.noteAt("101", "CI workflow run failed for feat/x branch", "example-org/example-repo", now)
	f.noteAt("100", "CI workflow run failed for main branch", "example-org/example-repo", now.Add(-2*time.Minute))

	c := f.server(t)
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := things(t, c)
	if len(got) != 1 {
		t.Fatalf("expected 1 coalesced billing thing, got %d: %v", len(got), keys(got))
	}
	th, ok := got["ci-billing:example-org"]
	if !ok {
		t.Fatalf("missing ci-billing:example-org, got %v", keys(got))
	}
	if th.Label != "Actions 受限" || th.Title != "example-org · GitHub Actions 账单/额度受限" || th.URL != "https://github.com/settings/billing" {
		t.Fatalf("unexpected billing thing: %+v", th)
	}

	// Settle closes stale per-branch CI items that were just folded into ci-billing:example-org.
	over := c.Settle(context.Background(), []string{"ci:example-org/example-repo@feat/x", "ci:example-org/example-repo@main"})
	if over["ci:example-org/example-repo@feat/x"] != "GitHub：已合并至账户 Actions 账单受限提醒" || over["ci:example-org/example-repo@main"] != "GitHub：已合并至账户 Actions 账单受限提醒" {
		t.Fatalf("unexpected settle output: %+v", over)
	}

	// Another push while billing cooldown is active must not bump or update ci-billing:example-org.
	f.mu.Lock()
	f.runs["feat/y"] = `[{"name":"CI","event":"pull_request","status":"completed","conclusion":"failure","check_suite_id":902,"updated_at":"2026-12-31T08:00:00Z"}]`
	f.mu.Unlock()
	f.noteAt("102", "CI workflow run failed for feat/y branch", "example-org/example-repo", now.Add(5*time.Minute))
	c.inbox.mu.Lock()
	c.inbox.fullAt = time.Time{}
	c.inbox.mu.Unlock()
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if after := things(t, c)["ci-billing:example-org"]; !after.At.Equal(th.At) {
		t.Fatalf("billing notice was bumped during 24h cooldown: before=%v after=%v", th.At, after.At)
	}

	// Transient check-suite API errors must NOT falsely close ci-billing:example-org.
	f.mu.Lock()
	f.checkSuites[902] = "ERROR"
	f.mu.Unlock()
	if c.followUpCI(context.Background()) {
		t.Fatal("transient check-suite failure must not settle billing notice")
	}
	if still := things(t, c)["ci-billing:example-org"]; still.Done != "" {
		t.Fatalf("billing notice closed on transient error: %+v", still)
	}

	// Once Actions recovers, followUpCI settles ci-billing:example-org.
	f.mu.Lock()
	f.runs["feat/x"] = `[{"name":"CI","event":"pull_request","status":"completed","conclusion":"success","updated_at":"2026-12-31T08:10:00Z"}]`
	f.mu.Unlock()
	if !c.followUpCI(context.Background()) {
		t.Fatal("expected followUpCI to settle billing notice after success")
	}
	if done := things(t, c)["ci-billing:example-org"]; done.Done != connector.DoneRead || done.Why != "GitHub：Actions 已恢复运行" {
		t.Fatalf("unexpected settled billing item: %+v", done)
	}
}

// When an already-open ci:<repo>@<branch> item hits billing on followUpCI and no ci-billing:<owner>
// exists yet, followUpCI creates ci-billing:<owner> before closing the branch item.
func TestCIFollowUpCreatesBillingReminderWhenFoldingBranchItem(t *testing.T) {
	oldRecheck := ciRecheck
	ciRecheck = 0
	t.Cleanup(func() { ciRecheck = oldRecheck })

	f := &fakeCI{
		branches: map[string]bool{"main": true},
		runs: map[string]string{
			"main": `[{"name":"CI","event":"push","status":"completed","conclusion":"failure","check_suite_id":0,"updated_at":"2026-12-31T07:50:49Z"}]`,
		},
	}
	now := time.Now().UTC().Truncate(time.Second)
	f.noteAt("301", "CI workflow run failed for main branch", "example-org/example-repo", now.Add(-10*time.Minute))
	c := f.server(t)
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := things(t, c); got["ci:example-org/example-repo@main"].Done != "" {
		t.Fatalf("expected open branch CI item initially: %+v", got)
	}

	// Subsequent follow-up sees billing suite annotation on the branch's failed run.
	f.mu.Lock()
	f.runs["main"] = `[{"name":"CI","event":"push","status":"completed","conclusion":"failure","check_suite_id":910,"updated_at":"2026-12-31T07:55:00Z"}]`
	f.checkSuites = map[int64]string{
		910: `[{"id":8100,"name":"verify","status":"completed","conclusion":"failure","output":{"annotations_count":1}}]`,
	}
	f.annotations = map[int64]string{
		8100: `[{"annotation_level":"failure","message":"The job was not started because recent account payments have failed or your spending limit needs to be increased."}]`,
	}
	f.mu.Unlock()
	if !c.followUpCI(context.Background()) {
		t.Fatal("expected followUpCI to fold branch item into billing notice")
	}
	got := things(t, c)
	branchItem := got["ci:example-org/example-repo@main"]
	billingItem, ok := got["ci-billing:example-org"]
	if branchItem.Done != connector.DoneRead || branchItem.Why != "GitHub：已合并至账户 Actions 账单受限提醒" {
		t.Fatalf("unexpected folded branch item: %+v", branchItem)
	}
	if !ok || billingItem.Done != "" || billingItem.Label != "Actions 受限" {
		t.Fatalf("expected created open ci-billing:example-org reminder, got %+v (present=%v)", billingItem, ok)
	}
}

// Scheduled workflow failures on default branches (e.g. cron sync) enter as FYI instead of Needs you.
func TestCIScheduledWorkflowOnDefaultBranchIsFYI(t *testing.T) {
	f := &fakeCI{
		branches: map[string]bool{"main": true},
		runs: map[string]string{
			"main": `[{"name":"Sync Upstream","event":"schedule","status":"completed","conclusion":"failure","check_suite_id":0,"updated_at":"2026-12-31T04:40:38Z"}]`,
		},
	}
	f.note("201", "Sync Upstream workflow run failed for main branch", "example-org/example-repo")
	c := f.server(t)
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	th := things(t, c)["ci:example-org/example-repo@main"]
	if th.Tier != connector.TierFYI || th.Why != "规则：定时工作流 CI 失败" {
		t.Fatalf("expected scheduled main failure to be fyi, got tier=%q why=%q", th.Tier, th.Why)
	}
}

// A newer failed run after the user read the CI notification makes the item unread again: GitHub sent no
// notification for that run, so the follow-up is the one move the user has not seen (#52205).
func TestCIFollowUpNewFailureResetsRead(t *testing.T) {
	oldRecheck := ciRecheck
	ciRecheck = 0
	t.Cleanup(func() { ciRecheck = oldRecheck })
	f := &fakeCI{branches: map[string]bool{"main": true}}
	base := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	f.noteAt("1", "CI workflow run failed for main branch", "example-org/example-repo", base)
	c := f.server(t)
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	const thread = "ci:example-org/example-repo@main"
	c.inbox.mu.Lock()
	c.inbox.things[thread].Read = true
	c.inbox.mu.Unlock()

	failed := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	f.mu.Lock()
	f.runs = map[string]string{"main": "[" + runJSON("CI", "completed", "failure", failed) + "]"}
	f.mu.Unlock()
	if !c.followUpCI(context.Background()) {
		t.Fatal("the newer failed run should move the item")
	}
	th := things(t, c)[thread]
	if th.Read {
		t.Fatalf("a newer failed run must make a read CI item unread again: %+v", th)
	}
	if !th.At.Equal(failed) || th.Last != failed.Format(time.RFC3339) ||
		th.Preview != "CI workflow run failed for main branch" {
		t.Fatalf("the item did not join the newer failure: %+v", th)
	}
}

// A CI item on one of my open PRs carries the PR's canonical URL as an external_object tag, and the tags
// describeCI adds survive the notification assembly merge instead of being overwritten (#52205).
func TestCIPRItemKeepsExternalObjectTag(t *testing.T) {
	f := &fakeCI{branches: map[string]bool{"feat/x": true}}
	f.note("1", "CI workflow run failed for feat/x branch", "example-org/example-repo")
	c := f.server(t)
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	th := things(t, c)["ci:example-org/example-repo@feat/x"]
	want := map[string]string{
		connector.TagRepo:           "example-org/example-repo",
		connector.TagBranch:         "feat/x",
		connector.TagExternalObject: "https://github.com/example-org/example-repo/pull/5",
	}
	if len(th.Tags) != len(want) {
		t.Fatalf("tags %+v, want exactly %v", th.Tags, want)
	}
	got := map[string]string{}
	for _, tag := range th.Tags {
		if _, dup := got[tag.Key]; dup {
			t.Fatalf("duplicate tag key %q in %+v", tag.Key, th.Tags)
		}
		got[tag.Key] = tag.Value
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("tag %s = %q, want %q (tags %+v)", key, got[key], value, th.Tags)
		}
	}
}
