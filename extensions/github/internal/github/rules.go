package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

// What of GitHub's notifications reaches the inbox, and how urgent it is (docs/inbox.md「连接器：GitHub」): the
// rules decide the tier, the model only what they cannot (a person's ordinary comment on my PR). CI failures are
// one item per repository and branch; branches pushed by automation are left out; the user picks which CI failures
// they want and mutes repositories (Options: 设置 › 连接器 › GitHub, or hub.json github.inbox).

// CI modes (InboxOptions.CI).
const (
	CIDefaultBranch = "default_branch" // only the default branch's failures
	CIMine          = "mine"           // and those of my own open PRs (the default); other branches as FYI
	CIAll           = "all"            // every branch's, as needing me
	CIOff           = "off"            // none
)

// DefaultIgnoreBranches are branches automation pushes all day (a training loop's train/<timestamp>).
var DefaultIgnoreBranches = []string{"train/*"}

// InboxOptions are the user's choices for GitHub's inbox.
type InboxOptions struct {
	CI         string   `json:"ci,omitempty"`
	MutedRepos []string `json:"muted_repos,omitempty"`
	// IgnoreBranches are path.Match patterns of branches whose CI never comes in; nil is DefaultIgnoreBranches.
	IgnoreBranches []string `json:"ignore_branches"`
}

func (o InboxOptions) ci() string {
	if o.CI == "" {
		return CIMine
	}
	return o.CI
}

func (o InboxOptions) muted(repo string) bool {
	return slices.ContainsFunc(o.MutedRepos, func(m string) bool { return strings.EqualFold(m, repo) })
}

func (o InboxOptions) ignoredBranch(branch string) bool {
	patterns := o.IgnoreBranches
	if patterns == nil {
		patterns = DefaultIgnoreBranches
	}
	for _, p := range patterns {
		if ok, _ := path.Match(p, branch); ok {
			return true
		}
	}
	return false
}

func (o InboxOptions) check() error {
	switch o.CI {
	case "", CIDefaultBranch, CIMine, CIAll, CIOff:
	default:
		return fmt.Errorf("ci must be %s, %s, %s or %s", CIDefaultBranch, CIMine, CIAll, CIOff)
	}
	for _, r := range o.MutedRepos {
		if !validRepo(r) {
			return fmt.Errorf("muted repository %q is not owner/name", r)
		}
	}
	for _, p := range o.IgnoreBranches {
		if _, err := path.Match(p, ""); err != nil || p == "" {
			return fmt.Errorf("bad branch pattern %q", p)
		}
	}
	return nil
}

func (c *Connector) options() InboxOptions {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opts
}

// Options are the inbox's choices as the app shows them (defaults filled in).
func (c *Connector) Options() json.RawMessage {
	o := c.options().withDefaults()
	if o.MutedRepos == nil {
		o.MutedRepos = []string{}
	}
	b, _ := json.Marshal(o)
	return b
}

func (o InboxOptions) withDefaults() InboxOptions {
	o.CI = o.ci()
	if o.IgnoreBranches == nil {
		o.IgnoreBranches = DefaultIgnoreBranches
	}
	return o
}

// SetOptions takes the user's choices; the notifications are read again under them at the next poll, and the hub
// settles what they leave out (Settle).
func (c *Connector) SetOptions(raw json.RawMessage) error {
	var o InboxOptions
	if err := json.Unmarshal(raw, &o); err != nil {
		return fmt.Errorf("options: %v", err)
	}
	if err := o.check(); err != nil {
		return err
	}
	st := &c.inbox
	st.mu.Lock()
	defer st.mu.Unlock()
	c.mu.Lock()
	old, next := c.opts.withDefaults(), o.withDefaults()
	c.opts = o
	c.mu.Unlock()
	if old.CI == next.CI && slices.Equal(old.MutedRepos, next.MutedRepos) && slices.Equal(old.IgnoreBranches, next.IgnoreBranches) {
		return nil
	}
	st.optionsGen++
	st.dirty = st.dirty || len(st.seen) != 0
	st.seen, st.fullAt = map[string]string{}, time.Time{}
	for thread, t := range st.things {
		if why := c.over(thread, o); why != "" && t.Done == "" {
			t.Done, t.Why = connector.DoneRead, why
			st.dirty = true
		}
	}
	return nil
}

// ---- CI ----

// ciTitle is a CheckSuite notification's title: "<workflow> workflow run[, Attempt #N] <status> for <branch> branch"
// (it has no URL: the branch is only in the title).
var ciTitle = regexp.MustCompile(`^(.+) workflow run(?:, Attempt #\d+)? (.+?) for (.+) branch$`)

type ciRun struct {
	workflow, status, branch string
}

func parseCI(title string) (ciRun, bool) {
	m := ciTitle.FindStringSubmatch(strings.TrimSpace(title))
	if m == nil {
		return ciRun{}, false
	}
	return ciRun{workflow: m[1], status: strings.ToLower(m[2]), branch: m[3]}, true
}

func (r ciRun) failed() bool {
	return r.status == "failed" || r.status == "timed out" || r.status == "failure"
}

// ciThread is the one item of a repository's branch: reruns and later failures join it.
func ciThread(repo, branch string) string { return "ci:" + repo + "@" + branch }

// billingThread is the single Inbox thread collapsing GitHub Actions billing/payment blocks per owner.
func billingThread(owner string) string { return "ci-billing:" + strings.ToLower(owner) }

func splitBillingThread(thread string) (owner string, ok bool) {
	owner, ok = strings.CutPrefix(thread, "ci-billing:")
	return owner, ok && owner != ""
}

func isBillingFailureMessage(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "recent account payments have failed") ||
		strings.Contains(lower, "spending limit needs to be increased") ||
		strings.Contains(lower, "account payments have failed")
}

func splitCIThread(thread string) (repo, branch string, ok bool) {
	rest, ok := strings.CutPrefix(thread, "ci:")
	if !ok {
		return "", "", false
	}
	repo, branch, ok = strings.Cut(rest, "@")
	return repo, branch, ok
}

// ciItemTitle names the repository as well as the branch: the items of several repositories' main differ.
func ciItemTitle(repo, branch string) string {
	return path.Base(repo) + " · " + branch + " 的 CI 失败"
}

// ciContext is a CI item's context, with its newest failure.
func ciContext(repo, branch string, pr int, failure string) string {
	where := branch + " 分支"
	if pr > 0 {
		where += fmt.Sprintf("（PR #%d）", pr)
	}
	return fmt.Sprintf("仓库 %s 的 CI（GitHub Actions）在 %s 上失败了：%s", repo, where, failure)
}

// ciMeta is what the follow-up check of a CI item needs.
type ciMeta struct {
	repo, branch string
	pr           int       // my open PR of the branch, 0 when none
	billingOwner string    // non-empty when folded into ci-billing:<owner>
	checked      time.Time // last follow-up check
}

type ciWorkflowRun struct {
	Name         string    `json:"name"`
	Event        string    `json:"event"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	CheckSuiteID int64     `json:"check_suite_id"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type ciCheckRun struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Output     struct {
		Title            string `json:"title"`
		Summary          string `json:"summary"`
		AnnotationsCount int    `json:"annotations_count"`
	} `json:"output"`
}

func (r ciCheckRun) failed() bool {
	return r.Conclusion == "failure" || r.Conclusion == "timed_out" || r.Conclusion == "action_required" || r.Conclusion == "startup_failure"
}

type ciCheckRunAnnotation struct {
	AnnotationLevel string `json:"annotation_level"`
	Message         string `json:"message"`
}

type ciInspection struct {
	billing             bool
	billingOwner        string
	billingMsg          string
	scheduled           bool
	confirmedNonBilling bool
}

func isFailedConclusion(conclusion string) bool {
	return conclusion == "failure" || conclusion == "timed_out" || conclusion == "startup_failure"
}

func checkSuiteRunsPath(repo string, suiteID int64) string {
	return fmt.Sprintf("/repos/%s/check-suites/%d/check-runs?per_page=10", repo, suiteID)
}

func checkRunAnnotationsPath(repo string, runID int64) string {
	return fmt.Sprintf("/repos/%s/check-runs/%d/annotations?per_page=5", repo, runID)
}

func (c *Connector) inspectBillingSuite(ctx context.Context, repo string, suiteID int64) (billing bool, msg string, conclusive bool) {
	if suiteID <= 0 || c.ratesLow() {
		return false, "", false
	}
	var res struct {
		Runs []ciCheckRun `json:"check_runs"`
	}
	if _, err := c.Get(ctx, checkSuiteRunsPath(repo, suiteID), &res); err != nil {
		return false, "", false
	}
	failedCount, nonBillingRuns, billingMsg, sawPending, hitLimit := 0, 0, "", false, false
	for _, cr := range res.Runs {
		if cr.Status != "completed" {
			sawPending = true
			continue
		}
		if !cr.failed() {
			continue
		}
		failedCount++
		if isBillingFailureMessage(cr.Output.Title) || isBillingFailureMessage(cr.Output.Summary) {
			if billingMsg == "" {
				billingMsg = firstNonEmptyStr(cr.Output.Summary, cr.Output.Title)
			}
			continue
		}
		if cr.Output.AnnotationsCount <= 0 {
			nonBillingRuns++
			continue
		}
		if failedCount > 5 {
			hitLimit = true
			break
		}
		var annotations []ciCheckRunAnnotation
		if _, err := c.Get(ctx, checkRunAnnotationsPath(repo, cr.ID), &annotations); err != nil {
			return false, "", false
		}
		matched := firstBillingAnnotation(annotations)
		if matched == "" {
			nonBillingRuns++
			continue
		}
		if billingMsg == "" {
			billingMsg = matched
		}
	}
	if failedCount == 0 {
		return false, "", false
	}
	if nonBillingRuns == 0 && !hitLimit && billingMsg != "" {
		return true, billingMsg, true
	}
	if nonBillingRuns > 0 && billingMsg == "" && !sawPending && !hitLimit {
		return false, "", true
	}
	return false, "", false
}

func firstBillingAnnotation(annotations []ciCheckRunAnnotation) string {
	for _, a := range annotations {
		if isBillingFailureMessage(a.Message) {
			return a.Message
		}
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// inspectRuns examines workflow runs for a branch to classify account-level billing
// blocks and schedule-only default-branch failures without holding inbox locks.
func (c *Connector) inspectRuns(ctx context.Context, repo string, runs []ciWorkflowRun, workflow string) ciInspection {
	if len(runs) == 0 {
		return ciInspection{}
	}
	settled := map[string]bool{}
	var matching []ciWorkflowRun
	allSchedule := true
	for _, r := range runs {
		if settled[r.Name] || r.Status != "completed" {
			continue
		}
		switch {
		case r.Conclusion == "success":
			settled[r.Name] = true
		case isFailedConclusion(r.Conclusion):
			settled[r.Name] = true
			if r.Event != "schedule" {
				allSchedule = false
			}
			if workflow == "" || strings.EqualFold(r.Name, workflow) {
				matching = append(matching, r)
			}
		}
	}
	if len(matching) == 0 {
		return ciInspection{}
	}
	owner, _, _ := strings.Cut(repo, "/")
	out := ciInspection{scheduled: allSchedule}
	billingCount, nonBillingCount, inconclusive := 0, 0, 0
	for _, r := range matching {
		b, msg, conclusive := c.inspectBillingSuite(ctx, repo, r.CheckSuiteID)
		switch {
		case b:
			billingCount++
			if out.billingMsg == "" {
				out.billingMsg = msg
			}
		case conclusive:
			nonBillingCount++
		default:
			inconclusive++
		}
	}
	if billingCount == len(matching) && owner != "" && out.billingMsg != "" {
		out.billing = true
		out.billingOwner = strings.ToLower(owner)
	}
	if billingCount == 0 && inconclusive == 0 && nonBillingCount == len(matching) {
		out.confirmedNonBilling = true
	}
	return out
}

func (c *Connector) inspectLatestFailedRun(ctx context.Context, repo, branch, workflow string) ciInspection {
	var runs struct {
		Runs []ciWorkflowRun `json:"workflow_runs"`
	}
	if _, err := c.Get(ctx, "/repos/"+repo+"/actions/runs?"+url.Values{"branch": {branch}, "per_page": {"20"}}.Encode(), &runs); err != nil {
		return ciInspection{}
	}
	return c.inspectRuns(ctx, repo, runs.Runs, workflow)
}

func newBillingThing(owner, repo, branch, workflow, msg string, at time.Time, avatar string) (connector.InboxThing, *ciMeta) {
	summary := "账户 Actions 账单或额度受限"
	if workflow != "" {
		summary = fmt.Sprintf("例如 %s/%s 的 %s 未能启动", repo, branch, workflow)
	} else if repo != "" {
		summary = fmt.Sprintf("例如 %s/%s 未能启动", repo, branch)
	}
	t := connector.InboxThing{
		Thread:  billingThread(owner),
		Kind:    "ci_failed",
		Label:   "Actions 受限",
		Sender:  "GitHub Actions",
		Preview: msg,
		At:      at,
		Title:   owner + " · GitHub Actions 账单/额度受限",
		URL:     "https://github.com/settings/billing",
		Tier:    connector.TierAction,
		Why:     "规则：GitHub Actions 账单或消费额度受限（非代码 CI 失败）",
		Context: fmt.Sprintf("GitHub 账户 %s 的 Actions 账单或消费额度受限（%s）：%s", owner, summary, msg),
		Avatar:  avatar,
	}
	return t, &ciMeta{repo: repo, branch: branch, billingOwner: owner, checked: time.Now()}
}

var (
	ciRecheck   = 10 * time.Minute // how often an open CI item is checked for a later failure or success, a deleted branch, a closed PR
	ciChecks    = 10               // follow-up checks per poll
	repoMetaFor = 24 * time.Hour   // how long a repository's default branch is remembered
	// ciFoldAfter is how long a failed run waits before the follow-up adds it to the item: GitHub notifies the
	// account that started a run about 20 seconds after it ends, and that notification is the same failure.
	ciFoldAfter = 3 * time.Minute
)

type repoMeta struct {
	defaultBranch string
	at            time.Time
}

// defaultBranch is the repository's default branch (main, master…), remembered for a day.
func (c *Connector) defaultBranch(ctx context.Context, repo string) (string, error) {
	st := &c.inbox
	st.mu.Lock()
	m, ok := st.repos[repo]
	st.mu.Unlock()
	if ok && time.Since(m.at) < repoMetaFor {
		return m.defaultBranch, nil
	}
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	if _, err := c.Get(ctx, "/repos/"+repo, &r); err != nil {
		return "", err
	}
	st.mu.Lock()
	if st.repos == nil {
		st.repos = map[string]repoMeta{}
	}
	st.repos[repo] = repoMeta{defaultBranch: r.DefaultBranch, at: time.Now()}
	st.mu.Unlock()
	return r.DefaultBranch, nil
}

// myOpenPR is my open PR from branch in repo, 0 when there is none.
func (c *Connector) myOpenPR(ctx context.Context, repo, branch, me string) (int, error) {
	owner, _, _ := strings.Cut(repo, "/")
	var prs []struct {
		Number int  `json:"number"`
		User   user `json:"user"`
	}
	q := url.Values{"head": {owner + ":" + branch}, "state": {"open"}}
	if _, err := c.Get(ctx, "/repos/"+repo+"/pulls?"+q.Encode(), &prs); err != nil {
		return 0, err
	}
	for _, p := range prs {
		if strings.EqualFold(p.User.Login, me) {
			return p.Number, nil
		}
	}
	return 0, nil
}

// describeCI makes a failed CI run into its branch's item, with the tier the options give; ok false: not for the
// inbox (a branch the user does not want).
func (c *Connector) describeCI(ctx context.Context, n notification, run ciRun, me string, o InboxOptions) (connector.InboxThing, *ciMeta, error) {
	repo := n.Repository.FullName
	info := c.inspectLatestFailedRun(ctx, repo, run.branch, run.workflow)
	if info.billing {
		if o.ci() == CIOff {
			return connector.InboxThing{}, nil, nil
		}
		t, meta := newBillingThing(info.billingOwner, repo, run.branch, run.workflow, info.billingMsg, n.UpdatedAt, c.ownerAvatar(n))
		return t, meta, nil
	}
	t := connector.InboxThing{Kind: "ci_failed", Label: "CI 失败", Sender: "GitHub Actions", Preview: n.Subject.Title, At: n.UpdatedAt,
		Title: ciItemTitle(repo, run.branch), URL: n.Repository.HTMLURL + "/actions?query=" + url.QueryEscape("branch:"+run.branch),
		Avatar: c.ownerAvatar(n)}
	def, err := c.defaultBranch(ctx, repo)
	if err != nil {
		return t, nil, err
	}
	pr := 0
	switch {
	case run.branch == def && info.scheduled:
		t.Tier, t.Why = connector.TierFYI, "规则：定时工作流 CI 失败"
	case run.branch == def:
		t.Tier, t.Why = connector.TierAction, "规则：默认分支的 CI 失败"
	case o.ci() == CIDefaultBranch:
		return t, nil, nil
	case o.ci() == CIAll:
		t.Tier, t.Why = connector.TierAction, "规则：CI 失败（设置为全部提醒）"
	default: // mine
		if pr, err = c.myOpenPR(ctx, repo, run.branch, me); err != nil {
			return t, nil, err
		}
		if pr > 0 {
			t.Tier, t.Why = connector.TierAction, "规则：你开着的 PR 的 CI 失败"
		} else {
			t.Tier, t.Why = connector.TierFYI, "规则：功能分支的 CI 失败"
		}
	}
	t.Context = ciContext(repo, run.branch, pr, n.Subject.Title)
	if pr > 0 {
		t.Tags = append(t.Tags, connector.Tag{Key: connector.TagExternalObject,
			Value: fmt.Sprintf("%s/pull/%d", n.Repository.HTMLURL, pr)})
	}
	return t, &ciMeta{repo: repo, branch: run.branch, pr: pr, checked: time.Now()}, nil
}

// followUpCI checks open CI items (at most ciChecks, each every ciRecheck). The branch green again (no workflow's
// newest run failed), the branch deleted, the PR merged or closed ends the item; a newer failed run joins it, since
// GitHub notifies only the account that started a run.
func (c *Connector) followUpCI(ctx context.Context) bool {
	gen := c.authGeneration()
	st := &c.inbox
	st.mu.Lock()
	var due []string
	for thread, m := range st.ci {
		if t := st.things[thread]; t != nil && t.Done == "" && time.Since(m.checked) >= ciRecheck {
			due = append(due, thread)
		}
	}
	st.mu.Unlock()
	slices.Sort(due)
	moved := false
	for i, thread := range due {
		if i >= ciChecks || c.ratesLow() {
			break
		}
		st.mu.Lock()
		meta := st.ci[thread]
		thing := st.things[thread]
		if meta == nil || thing == nil || thing.Done != "" || c.authGeneration() != gen {
			st.mu.Unlock()
			continue
		}
		m := *meta
		meta.checked = time.Now()
		st.mu.Unlock()
		now := time.Now()
		check, err := c.ciCheck(ctx, m, now)
		if err != nil {
			continue
		}
		st.mu.Lock()
		if t := st.things[thread]; c.authGeneration() == gen && t != nil && t.Done == "" {
			switch {
			case check.over != "":
				if check.billingThing != nil {
					st.ensureBillingThing(thread, t, check, now)
				}
				t.Done, t.Why, moved = connector.DoneRead, check.over, true
				if m.billingOwner != "" {
					st.clearBillingTracking(m.billingOwner)
				}
				st.dirty = true
			case check.failed.at.After(t.At):
				// News the user has not seen, even if they read the item's notification: GitHub sent none of this run.
				t.At, t.Last = check.failed.at, check.failed.at.UTC().Format(time.RFC3339)
				t.Read = false
				t.Preview = check.failed.workflow + " workflow run failed for " + m.branch + " branch" // as GitHub titles its notification
				t.Context = ciContext(m.repo, m.branch, m.pr, t.Preview)
				moved, st.dirty = true, true
			}
		}
		st.mu.Unlock()
	}
	return moved
}

func (st *inboxState) clearBillingTracking(owner string) {
	delete(st.billingAt, owner)
	prefix := "ci:" + owner + "/"
	for th := range st.billingThreads {
		if strings.HasPrefix(strings.ToLower(th), prefix) {
			delete(st.billingThreads, th)
		}
	}
}

func (st *inboxState) ensureBillingThing(sourceThread string, sourceThing *connector.InboxThing, check ciState, now time.Time) {
	if st.billingThreads == nil {
		st.billingThreads = map[string]bool{}
	}
	st.billingThreads[sourceThread] = true
	if check.billingMeta == nil || check.billingMeta.billingOwner == "" {
		return
	}
	owner := check.billingMeta.billingOwner
	bThread := billingThread(owner)
	lastAt, seenCooldown := st.billingAt[owner]
	inCooldown := seenCooldown && now.Sub(lastAt) < billingCooldown
	existing := st.things[bThread]
	if (existing == nil || existing.Done != "") && !inCooldown {
		bt := *check.billingThing
		if bt.Avatar == "" && sourceThing != nil {
			bt.Avatar = sourceThing.Avatar
		}
		bt.Last = bt.At.UTC().Format(time.RFC3339)
		if st.things == nil {
			st.things = map[string]*connector.InboxThing{}
		}
		if st.ci == nil {
			st.ci = map[string]*ciMeta{}
		}
		if st.billingAt == nil {
			st.billingAt = map[string]time.Time{}
		}
		st.things[bThread] = &bt
		st.ci[bThread] = check.billingMeta
		st.billingAt[owner] = now
	}
}

// ciState is what a follow-up check found: why the item is over ("" while it is not), else the branch's newest
// failed run settled long enough to add (zero when none).
type ciState struct {
	over         string
	billingThing *connector.InboxThing
	billingMeta  *ciMeta
	failed       struct {
		workflow string
		at       time.Time
	}
}

// ciCheck reads where a CI item's branch stands now (now: the check's time).
func (c *Connector) ciCheck(ctx context.Context, m ciMeta, now time.Time) (ciState, error) {
	var s ciState
	if m.pr > 0 {
		var pr struct {
			State  string `json:"state"`
			Merged bool   `json:"merged"`
		}
		if _, err := c.Get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", m.repo, m.pr), &pr); err != nil {
			return s, err
		}
		if pr.Merged {
			s.over = "GitHub：PR 已合并"
			return s, nil
		}
		if pr.State == "closed" {
			s.over = "GitHub：PR 已关闭"
			return s, nil
		}
	}
	var runs struct {
		Runs []ciWorkflowRun `json:"workflow_runs"`
	}
	if _, err := c.Get(ctx, "/repos/"+m.repo+"/actions/runs?"+url.Values{"branch": {m.branch}, "per_page": {"20"}}.Encode(), &runs); err != nil {
		return s, err
	}
	// Each workflow stands where its newest run that succeeded or failed left it (newest first; runs still going,
	// cancelled or skipped say neither). The failure a workflow offers to add is its newest one settled for
	// ciFoldAfter: one too fresh is passed over for an earlier one, but not past a success.
	settled, offered, failing := map[string]bool{}, map[string]bool{}, false
	for _, r := range runs.Runs {
		if offered[r.Name] || r.Status != "completed" {
			continue
		}
		switch r.Conclusion {
		case "success":
			settled[r.Name], offered[r.Name] = true, true
		case "failure", "timed_out", "startup_failure":
			if !settled[r.Name] {
				settled[r.Name], failing = true, true
			}
			if now.Sub(r.UpdatedAt) >= ciFoldAfter {
				offered[r.Name] = true
				if r.UpdatedAt.After(s.failed.at) {
					s.failed.workflow, s.failed.at = r.Name, r.UpdatedAt
				}
			}
		}
	}
	green := len(settled) > 0 && !failing
	if m.billingOwner != "" {
		if green {
			s.over = "GitHub：Actions 已恢复运行"
			return s, nil
		}
		if len(runs.Runs) > 0 && c.inspectRuns(ctx, m.repo, runs.Runs, "").confirmedNonBilling {
			s.over = "GitHub：Actions 已恢复运行"
		}
		return s, nil
	}
	if green {
		s.over = "GitHub：后来成功了"
		return s, nil
	}
	if info := c.inspectRuns(ctx, m.repo, runs.Runs, ""); len(runs.Runs) > 0 && info.billing {
		if c.options().ci() == CIOff {
			s.over = "GitHub：CI 失败已设为不提醒"
			return s, nil
		}
		at := s.failed.at
		if at.IsZero() {
			at = now
		}
		bt, bm := newBillingThing(info.billingOwner, m.repo, m.branch, s.failed.workflow, info.billingMsg, at, "")
		s.billingThing = &bt
		s.billingMeta = bm
		s.over = "GitHub：已合并至账户 Actions 账单受限提醒"
		return s, nil
	}
	code, _, err := c.request(ctx, http.MethodGet, "/repos/"+m.repo+"/branches/"+url.PathEscape(m.branch), nil, nil, nil)
	if code == http.StatusNotFound {
		s.over = "GitHub：分支已删除"
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, nil
}

// ---- settling what the hub still has open ----

// over says why a thread is out of the inbox under the options without asking GitHub ("" while it is in).
func (c *Connector) over(thread string, o InboxOptions) string {
	if strings.HasPrefix(thread, "notification:") {
		return "GitHub 降噪：CI 失败改为按分支合并成一条"
	}
	if _, ok := splitBillingThread(thread); ok {
		if o.ci() == CIOff {
			return "GitHub：CI 失败已设为不提醒"
		}
		return ""
	}
	repo := thread
	if r, branch, ok := splitCIThread(thread); ok {
		repo = r
		switch {
		case o.ignoredBranch(branch):
			return "GitHub：自动分支的 CI 不提醒"
		case o.ci() == CIOff:
			return "GitHub：CI 失败已设为不提醒"
		}
	} else if rest, ok := strings.CutPrefix(thread, "subject:"); ok {
		repo, _, _ = strings.Cut(rest, "@")
	} else if r, _, ok := strings.Cut(thread, "#"); ok {
		repo = r
	}
	if o.muted(repo) {
		return "GitHub：仓库已静音"
	}
	return ""
}

// Settle closes the hub's open GitHub items the current rules leave out: CI items made one per notification
// (before CI failures were merged per branch), muted repositories, branches and CI the user does not want.
func (c *Connector) Settle(_ context.Context, threads []string) map[string]string {
	o := c.options()
	st := &c.inbox
	st.mu.Lock()
	defer st.mu.Unlock()
	out := map[string]string{}
	for _, t := range threads {
		if why := c.over(t, o); why != "" {
			out[t] = why
		} else if st.billingThreads[t] && st.things[t] == nil {
			out[t] = "GitHub：已合并至账户 Actions 账单受限提醒"
		}
	}
	return out
}
