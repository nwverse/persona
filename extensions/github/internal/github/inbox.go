package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

// The inbox (docs/plan-connectors.md「四 · 收件箱」): GitHub's unread notifications that ask something of the user —
// a review request, an @, a new comment or review on their PR / issue, their CI failing, an assignment — one thing
// per PR / issue. Polled (the hub has no public address for webhooks) at the pace GitHub asks for.

type inboxState struct {
	mu             sync.Mutex
	things         map[string]*connector.InboxThing // by thread
	seen           map[string]string                // notification id -> the updated_at already read
	lastModified   string                           // of the last notifications answer, for If-Modified-Since
	lastPoll       time.Time                        // start of the last successful notification scan
	fullAt         time.Time                        // start of the last full scan
	ci             map[string]*ciMeta               // CI items, by thread (rules.go)
	repos          map[string]repoMeta              // repositories' default branches (rules.go)
	marks          map[string]*readMark             // by thread: whether its thing was read on GitHub (memory only)
	billingAt      map[string]time.Time             // owner -> last emitted ci-billing notification time
	billingThreads map[string]bool                  // original ci:repo@branch threads folded into ci-billing
	messages       map[string]inboxMessageRecord
	optionsGen     uint64
	loadedFor      string
	loadedScope    string
	restored       bool
	dirty          bool
}

const (
	pollOverlap     = 5 * time.Second
	billingCooldown = 24 * time.Hour // coalesce repeat account-billing notices per owner
)

var (
	pollDefault       = 60 * time.Second   // when GitHub does not say (X-Poll-Interval)
	fullEvery         = 10 * time.Minute   // read everything now and then: a notification read on GitHub may not change Last-Modified
	maxDetails        = 30                 // threads read per poll; the rest wait for the next
	notificationPages = 10                 // pages of 50 notifications read per poll (GitHub's largest page)
	forgetAfter       = 8 * 24 * time.Hour // things kept for the hub to settle its items, like its own inboxForget
	contextMoves      = 8                  // newest comments / reviews in a thing's context
	reviewPages       = 10                 // pages of a PR's reviews read (100 each)
	readAfter         = 2                  // list reads in a row a thing must be missing from to count as read on GitHub
)

type notification struct {
	ID        string    `json:"id"`
	Reason    string    `json:"reason"`
	UpdatedAt time.Time `json:"updated_at"`
	Subject   struct {
		Title string `json:"title"`
		URL   string `json:"url"`
		Type  string `json:"type"` // PullRequest | Issue | CheckSuite | Release | Discussion…
	} `json:"subject"`
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
		Owner    person `json:"owner"` // an organisation or a person: the row's picture when no one else moved (rowAvatar)
	} `json:"repository"`
}

// Watch polls the notifications until ctx ends, saying ScopeInbox when a thing changed.
func (c *Connector) Watch(ctx context.Context, changed func(connector.Scope)) error {
	for {
		wait := pollDefault
		if finish, ok := c.beginWork(); ok {
			var pollErr error
			func() {
				defer finish()
				if c.signedIn() {
					w, moved, err := c.poll(ctx)
					if err != nil {
						pollErr = err
						return
					}
					if moved {
						changed(connector.ScopeInbox)
					}
					wait = max(w, pollDefault)
				}
			}()
			if pollErr != nil {
				return pollErr
			}
		} else {
			// Draining for package replacement: skip this poll (including its cursor save), keep watching, and
			// retry at the default interval after resume. The timer below is deliberately outside the gate.
			wait = pollDefault
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-c.watchPoke:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// poll reads the unread notifications (not at all when nothing changed: 304), follows up the open CI items that are
// due, and returns how long GitHub wants the next poll to wait and whether a thing changed. They come 50 to a page,
// newest first: poll follows the pages up to notificationPages (only the first while requests run low).
func (c *Connector) poll(ctx context.Context) (time.Duration, bool, error) {
	if left := c.pauseLeft(); left > 0 {
		return left, false, nil // a 429 or rate-limited 403 asked for no requests until then
	}
	started := c.now()
	gen := c.authGeneration()
	st := &c.inbox
	st.mu.Lock()
	c.restoreInboxLocked()
	optionsGen := st.optionsGen
	hdr := http.Header{}
	path := "/notifications?per_page=50"
	// A thing missing from the last list read is settled by the next one: read in full, not answered with a
	// conditional window or a 304, so an offset shift or a failed page cannot hide it again.
	full := st.lastPoll.IsZero() || started.Before(st.lastPoll) || started.Sub(st.fullAt) >= fullEvery || st.unsure()
	if !full {
		path += "&since=" + url.QueryEscape(st.lastPoll.Add(-pollOverlap).UTC().Format(time.RFC3339))
		if st.lastModified != "" {
			hdr.Set("If-Modified-Since", st.lastModified)
		}
	}
	st.mu.Unlock()

	var ns []notification
	code, h, err := c.request(ctx, http.MethodGet, path, hdr, nil, &ns)
	if err != nil {
		if left := c.pauseLeft(); left > 0 {
			return max(left, pollDefault), false, nil // wait out the limit instead of restarting Watch immediately
		}
		return 0, false, err
	}
	complete := code != http.StatusNotModified
	for page, ph := 1, h; code != http.StatusNotModified; page++ {
		next, more := nextPage(ph, c.api)
		if !more {
			break
		}
		if next == "" || page == notificationPages || c.ratesLow() {
			complete = false
			break
		}
		var batch []notification
		var pageCode int
		pageCode, ph, err = c.request(ctx, http.MethodGet, next, nil, nil, &batch)
		if err != nil || pageCode == http.StatusNotModified {
			complete = false // what was read still comes in; the rest next time
			break
		}
		ns = append(ns, batch...)
	}
	wait := parsePollInterval(h.Get("X-Poll-Interval"))
	if c.authGeneration() != gen {
		return wait, false, nil
	}

	var moved, retry, moreDetails bool
	if code != http.StatusNotModified {
		moved, retry, moreDetails = c.applyNotifications(ctx, ns, full, complete, started, gen, optionsGen)
	}
	st.mu.Lock()
	if c.authGeneration() != gen || st.optionsGen != optionsGen {
		st.mu.Unlock()
		return wait, false, nil
	}
	if retry {
		// The same notification must be fetched again even when GitHub's Last-Modified is unchanged.
		st.lastModified = ""
		st.mu.Unlock()
		return wait, false, nil
	}
	switch {
	case code == http.StatusNotModified:
		st.lastPoll = started
	case !moreDetails && (complete || (full && err == nil)):
		st.lastPoll, st.lastModified = started, h.Get("Last-Modified")
		if full {
			st.fullAt = started
		}
	default:
		// Keep the old watermark and retry missing pages or budgeted details without a validator.
		st.lastModified = ""
	}
	st.mu.Unlock()
	// Open CI items are followed up even when the notifications return 304.
	if c.followUpCI(ctx) {
		moved = true
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if c.authGeneration() != gen || st.optionsGen != optionsGen {
		return wait, false, nil
	}
	if code == http.StatusNotModified {
		st.pruneInboxThings(started, nil, false, false, time.Time{})
	}
	c.saveInboxLocked()
	moved = moved || st.restored
	st.restored = false
	return wait, moved, nil
}

func parsePollInterval(raw string) time.Duration {
	v := strings.TrimSpace(raw)
	if v == "" {
		return pollDefault
	}
	secs, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(v, "-") {
			return time.Duration(math.MaxInt64)
		}
		return pollDefault
	}
	if secs <= 0 {
		return pollDefault
	}
	if secs > math.MaxInt64/int64(time.Second) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(secs) * time.Second
}

// acceptBillingNotification folds a billing-blocked branch thread into the owner's single
// ci-billing:<owner> thread and enforces the 24h billing cooldown.
func (c *Connector) acceptBillingNotification(gen, optionsGen uint64, owner string, at, now time.Time, pending map[string]*connector.InboxThing, billingPending map[string]time.Time, billingThreads, unread map[string]bool, sourceThread string) (string, bool) {
	billingThreads[sourceThread] = true
	thread := billingThread(owner)
	unread[thread] = true
	st := &c.inbox
	st.mu.Lock()
	if c.authGeneration() != gen || st.optionsGen != optionsGen {
		st.mu.Unlock()
		return thread, true
	}
	lastBilling, ok := st.billingAt[owner]
	_, alreadyPending := billingPending[owner]
	olderBilling := pending[thread] != nil && at.Before(pending[thread].At)
	if st.things[thread] != nil && at.Before(st.things[thread].At) {
		olderBilling = true
	}
	st.mu.Unlock()
	if (ok && now.Sub(lastBilling) < billingCooldown) || alreadyPending || olderBilling {
		return thread, true
	}
	billingPending[owner] = now
	return thread, false
}

// applyNotifications reads the threads that moved (at most maxDetails, none while requests run low) and, when the
// list read was unfiltered (full), accounts for things missing from it. A complete list confirms a thing read on
// GitHub; an incomplete list (pages capped or failed) confirms only things whose own newest notification is newer
// than the oldest one read. A cursor store failure leaves the round unpublished and asks poll to fetch again.
func (c *Connector) applyNotifications(ctx context.Context, ns []notification, full, complete bool, now time.Time, gen, optionsGen uint64) (moved, retry, moreDetails bool) {
	st := &c.inbox
	me := c.Status(ctx).Account
	budget := maxDetails
	// The oldest notification in the whole answer, filtered ones included: it is the watermark a partial list
	// reaches, so a notification newer than it would have been on the pages read.
	var oldest time.Time
	for _, n := range ns {
		if oldest.IsZero() || n.UpdatedAt.Before(oldest) {
			oldest = n.UpdatedAt
		}
	}
	unread := map[string]bool{}
	seen := map[string]string{}
	pending := map[string]*connector.InboxThing{}
	pendingCI := map[string]*ciMeta{}
	billingPending := map[string]time.Time{}
	billingThreads := map[string]bool{}
	o, f := c.options(), c.inboxFilter()
	for _, n := range ns {
		kind, label := classify(n)
		thread := threadOf(n)
		var run ciRun
		if kind == "ci_failed" {
			var ok bool
			run, ok = parseCI(n.Subject.Title)
			if ok {
				thread = ciThread(n.Repository.FullName, run.branch)
			}
			// Unread on GitHub, whatever the inbox makes of it below (a reason it leaves out, a muted repository).
			unread[thread] = true
			if !ok || o.ignoredBranch(run.branch) || o.ci() == CIOff {
				continue
			}
		} else {
			unread[thread] = true
		}
		if o.muted(n.Repository.FullName) {
			continue
		}
		if kind == "" || !f.lets(n.Repository.FullName, kind) {
			continue
		}
		stamp := n.UpdatedAt.UTC().Format(time.RFC3339)
		st.mu.Lock()
		knownStamp, stagedSeen := seen[n.ID]
		if !stagedSeen {
			knownStamp = st.seen[n.ID]
		}
		known := knownStamp == stamp
		// Notifications come newest first and a CI thread gathers many: one older than the thread's thing is an
		// earlier move, and the thing keeps the newest (InboxThing.At).
		staged := pending[thread]
		previous := staged
		if previous == nil {
			previous = st.things[thread]
		}
		older := !known && previous != nil && n.UpdatedAt.Before(previous.At)
		st.mu.Unlock()
		if older {
			seen[n.ID] = stamp
		}
		if known || older {
			continue
		}
		if budget == 0 || c.ratesLow() { // checked per thread: a detail read may have hit the limit
			moreDetails = true
			continue
		}
		budget--
		var thing connector.InboxThing
		var err error
		switch {
		case kind == "ci_failed" && !run.failed():
			// A run of the branch that did not fail (succeeded, cancelled): after a success the follow-up checks in
			// this poll whether the branch's item is over (followUpCI: every workflow's newest run).
			seen[n.ID] = stamp
			if run.status == "succeeded" {
				if meta := pendingCI[thread]; meta != nil {
					meta.checked = time.Time{}
				} else {
					pendingCI[thread] = nil // Check the existing item again if it is open.
				}
			}
			continue
		case kind == "ci_failed":
			var meta *ciMeta
			thing, meta, err = c.describeCI(ctx, n, run, me, o)
			if err == nil {
				if meta == nil {
					seen[n.ID] = stamp
					continue
				}
				if meta.billingOwner != "" {
					var skip bool
					thread, skip = c.acceptBillingNotification(gen, optionsGen, meta.billingOwner, n.UpdatedAt, now, pending, billingPending, billingThreads, unread, thread)
					if skip {
						seen[n.ID] = stamp
						continue
					}
				}
				pendingCI[thread] = meta
			}
		default:
			var last string
			if staged != nil {
				last = staged.Last
			}
			thing, err = c.describe(ctx, n, me, last)
		}
		if err != nil {
			if c.ratesLow() || !isPermanentDetailError(err) {
				moreDetails = true
			} else {
				// Skip unchanged notifications on permanent detail refusals so they
				// cannot keep consuming the detail budget; a newer updated_at retries.
				seen[n.ID] = stamp
			}
			continue
		}
		if thing.Label == "" {
			thing.Label = label
		}
		thing.Thread, thing.Kind = thread, kind
		if thing.Last == "" { // describe's newest comment or review names a PR's or issue's move; else the notification
			thing.Last = stamp
		}
		// describe/describeCI may already carry tags of their own (a CI item's external PR URL); keep them.
		thing.Tags = append(tagsOf(n, run, kind, thing.Sender), thing.Tags...)
		seen[n.ID] = stamp
		pending[thread] = &thing
	}

	cursors := make(map[string]messageCursorUpdate, len(pending))
	for thread, thing := range pending {
		if strings.HasPrefix(thing.Last, messageLastPrefix) {
			cursors[thread] = messageCursorUpdate{last: thing.Last, notifiedAt: thing.At}
		}
	}
	if err := c.saveMessageCursors(ctx, me, cursors, now.UTC(), gen); err != nil {
		return false, true, false
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if c.authGeneration() != gen || st.optionsGen != optionsGen {
		return false, false, false
	}
	if st.things == nil {
		st.things = map[string]*connector.InboxThing{}
	}
	if st.seen == nil {
		st.seen = map[string]string{}
	}
	for id, stamp := range seen {
		if st.seen[id] != stamp {
			st.seen[id], st.dirty = stamp, true
		}
	}
	for thread, thing := range pending {
		st.things[thread] = thing
		m := st.marks[thread]
		if m == nil {
			if st.marks == nil {
				st.marks = map[string]*readMark{}
			}
			m = &readMark{}
			st.marks[thread] = m
		}
		// notified is the notification's updated_at (thing.At), not the thing's time: the CI follow-up moves a
		// thing to later runs GitHub sent no notification of. A fresh notification only moves it forward and
		// starts the missing count again.
		if thing.At.After(m.notified) {
			m.notified = thing.At
		}
		m.missing = 0
	}
	for thread, meta := range pendingCI {
		if meta != nil {
			if st.ci == nil {
				st.ci = map[string]*ciMeta{}
			}
			st.ci[thread] = meta
		} else if known := st.ci[thread]; known != nil {
			known.checked = time.Time{}
		}
	}
	if len(billingPending) > 0 && st.billingAt == nil {
		st.billingAt = make(map[string]time.Time, len(billingPending))
	}
	for owner, at := range billingPending {
		st.billingAt[owner] = at
	}
	if len(billingThreads) > 0 && st.billingThreads == nil {
		st.billingThreads = make(map[string]bool, len(billingThreads))
	}
	for th := range billingThreads {
		st.billingThreads[th] = true
	}
	moved = len(pending) != 0
	st.dirty = st.dirty || moved
	if full && complete {
		st.pruneInboxSeen(now, ns)
	}
	reconciled := st.pruneInboxThings(now, unread, full, complete, oldest)
	return moved || reconciled, false, moreDetails
}

func (st *inboxState) pruneInboxSeen(now time.Time, ns []notification) {
	listed := make(map[string]bool, len(ns))
	for _, n := range ns {
		listed[n.ID] = true
	}
	for id, stamp := range st.seen {
		if listed[id] {
			continue
		}
		if at, err := time.Parse(time.RFC3339, stamp); err != nil || now.Sub(at) > forgetAfter {
			delete(st.seen, id)
			st.dirty = true
		}
	}
}

// readMark says whether a thing's notification is still in GitHub's unread list. It lives in memory only, like the
// poll cursor: a thread restored from disk has no mark and is never inferred read.
type readMark struct {
	// notified is the updated_at of the newest notification the thing came from. The thing's At is not always
	// that: the CI follow-up moves it to later runs GitHub sent no notification of. Zero is unknown: nothing is
	// inferred.
	notified time.Time
	// missing counts the list reads in a row the thing was missing from while that notification would have been
	// in them (missedAgain).
	missing int
}

// missedAgain counts the unread list just read (newest first; oldest is its oldest notification) for t, the
// thread's thing, gone from it (not in it, nor read or done already), and says whether t now counts as read on
// GitHub: gone from readAfter list reads in a row that would have had its own newest notification, the whole list
// being read (it ended on a short page) or reaching past that notification. GitHub pages by offset, not from a
// snapshot: a notification read, or moved to the top by new activity, while the poll is between pages shifts the
// rest, so one still unread can be on no page once (the next poll reads the list in full at once: unsure). A thing
// the CI follow-up moved past its notification never counts: GitHub sent no notification of the later run, so
// reading an earlier one says nothing of it. st.mu is held.
func (m *readMark) missedAgain(t *connector.InboxThing, gone, complete bool, oldest time.Time) bool {
	listed := complete || (!oldest.IsZero() && m.notified.After(oldest))
	if !gone || !listed || m.notified.IsZero() || t.At.After(m.notified) {
		m.missing = 0
		return false
	}
	if m.missing++; m.missing < readAfter {
		return false
	}
	m.missing = 0
	return true
}

// unsure says whether a thing was missing from the last list read without counting as read yet (missedAgain), so
// the next poll omits the conditional window and validator and reads the list in full. st.mu is held.
func (st *inboxState) unsure() bool {
	for _, m := range st.marks {
		if m.missing > 0 {
			return true
		}
	}
	return false
}

// pruneInboxThings accounts for things absent from the list read and forgets old ones. full means the request
// carried no time window, complete that the list ended on a short page (or was empty), and oldest is the oldest
// notification in the answer, filtered ones included. st.mu is held.
func (st *inboxState) pruneInboxThings(now time.Time, unread map[string]bool, full, complete bool, oldest time.Time) (moved bool) {
	for thread, t := range st.things {
		open := !t.Read && t.Done == ""
		if full {
			if m := st.marks[thread]; m != nil &&
				m.missedAgain(t, !unread[thread] && open, complete, oldest) {
				t.Read, moved = true, true
				st.dirty = true
			}
		}
		if open && (!full || unread[thread] || !complete) {
			// An open item may predate retention. Only a complete full scan can confirm that its notification
			// is gone; a partial or time-windowed read keeps it.
			continue
		}
		if now.Sub(t.At) > forgetAfter {
			delete(st.things, thread)
			delete(st.marks, thread)
			delete(st.ci, thread)
			st.dirty = true
		}
	}
	return moved
}

// isPermanentDetailError reports whether a thread-detail read failed with a non-retryable 4xx refusal
// (such as a deleted PR or permanently inaccessible repo), so transient 5xx/rate-limit/network failures
// keep the poll watermark for immediate retry while permanent 4xx errors do not stall the inbox.
func isPermanentDetailError(err error) bool {
	if err == nil || archive.RateLimited(nil, err) {
		return false
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "GitHub ") {
		return false
	}
	_, rest, ok := strings.Cut(msg, ": ")
	if !ok {
		return false
	}
	codeStr, _, _ := strings.Cut(rest, " ")
	code, parseErr := strconv.Atoi(codeStr)
	if parseErr != nil {
		return false
	}
	return code >= 400 && code < 500 &&
		code != http.StatusUnauthorized &&
		code != http.StatusProxyAuthRequired &&
		code != http.StatusRequestTimeout &&
		code != http.StatusTooManyRequests
}

var linkNext = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// nextPage is the path of the next page a list answer's Link header names, and whether it names one. A next page
// outside api (not GitHub's own) is not followed: "", true.
func nextPage(h http.Header, api string) (string, bool) {
	m := linkNext.FindStringSubmatch(h.Get("Link"))
	if m == nil {
		return "", false
	}
	if !strings.HasPrefix(m[1], api+"/") {
		return "", true
	}
	return strings.TrimPrefix(m[1], api), true
}

// tagsOf is what a notification's thing is about: its repository, who made the newest move (a person's PR / issue
// move; CI has nobody), a CI failure's branch.
func tagsOf(n notification, run ciRun, kind, sender string) []connector.Tag {
	repo := n.Repository.FullName
	tags := []connector.Tag{{Key: connector.TagRepo, Value: strings.ToLower(repo), Name: repo}}
	if kind == "ci_failed" {
		return append(tags, connector.Tag{Key: connector.TagBranch, Value: run.branch, Name: run.branch})
	}
	if sender != "" {
		tags = append(tags, connector.Tag{Key: connector.TagSender, Value: strings.ToLower(sender), Name: sender})
	}
	return tags
}

// classify says whether a notification is for the inbox: its kind and its tag. The tier is the rules' (describe,
// describeCI).
func classify(n notification) (kind, label string) {
	switch n.Reason {
	case "review_requested":
		return "review_requested", "请你 review"
	case "mention":
		return "mention", "@我"
	case "team_mention":
		return "team_mention", "@了你的团队"
	case "assign":
		return "assign", "分配给你"
	case "author":
		if n.Subject.Type == "PullRequest" {
			return "author", "你的 PR 有新动静"
		}
		if n.Subject.Type == "Issue" {
			return "author", "你的 issue 有新动静"
		}
	case "ci_activity":
		if n.Subject.Type == "CheckSuite" || n.Subject.URL == "" {
			return "ci_failed", "CI 失败"
		}
	}
	return "", ""
}

var (
	subjectURL = regexp.MustCompile(`/repos/([^/]+/[^/]+)/(?:issues|pulls)/(\d+)$`)
	commitURL  = regexp.MustCompile(`/repos/[^/]+/[^/]+/commits/([0-9a-fA-F]+)$`)
)

// threadOf is the PR / issue a notification is about ("example-org/example-repo#12"), so a review request and an @
// on the same PR are one thing; anything else (a Discussion, a commit) is its own notification. These are not
// "notification:<id>": that is what CI items were before they were merged per branch, and Settle closes those.
func threadOf(n notification) string {
	if m := subjectURL.FindStringSubmatch(n.Subject.URL); m != nil {
		return m[1] + "#" + m[2]
	}
	return subjectThread(n.Repository.FullName, n.ID)
}

func subjectThread(repo, id string) string { return "subject:" + repo + "@" + id }

// move is a comment or a review, for the preview and the context.
type move struct {
	id              string
	who, verb, text string
	at              time.Time
	bot             bool
	state           string // a review's: APPROVED, CHANGES_REQUESTED, COMMENTED
	by              user   // who made it, for the row's picture (rowAvatar)
}

// isBot: an app's account (dependabot[bot], a CI bot).
func isBot(u user) bool { return u.Type == "Bot" || strings.HasSuffix(u.Login, "[bot]") }

// describe reads what the notification is about: the PR / issue, its newest comments and reviews, whether it is
// over (merged, closed, the review request withdrawn) or the user has answered.
func (c *Connector) describe(ctx context.Context, n notification, me, previousLast string) (connector.InboxThing, error) {
	t := connector.InboxThing{Title: n.Subject.Title, At: n.UpdatedAt}
	m := subjectURL.FindStringSubmatch(n.Subject.URL)
	if m == nil { // a Discussion (GitHub gives no URL for it), a commit, a release: only its title to show
		t.Preview, t.URL = n.Subject.Title, n.Repository.HTMLURL
		switch sha := commitURL.FindStringSubmatch(n.Subject.URL); {
		case n.Subject.Type == "Discussion":
			t.URL += "/discussions"
		case sha != nil:
			t.URL += "/commit/" + sha[1]
		}
		t.Context = fmt.Sprintf("GitHub 仓库 %s 的 %s：%s\n%s", n.Repository.FullName, n.Subject.Type, n.Subject.Title, t.URL)
		t.Tier, t.Why = tierOf(n.Reason, user{}, nil)
		t.Avatar = c.ownerAvatar(n) // nobody's move was read: the repository's picture
		return t, nil
	}
	repo, number := m[1], m[2]
	var it struct {
		Title          string `json:"title"`
		State          string `json:"state"`
		User           user   `json:"user"`
		Body           string `json:"body"`
		HTMLURL        string `json:"html_url"`
		Comments       int    `json:"comments"`
		ReviewComments int    `json:"review_comments"`
		Merged         bool   `json:"merged"`
		Locked         bool   `json:"locked"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Reviewers []user `json:"requested_reviewers"`
		Teams     []struct {
			Slug string `json:"slug"`
		} `json:"requested_teams"`
	}
	pr := n.Subject.Type == "PullRequest"
	path := fmt.Sprintf("/repos/%s/issues/%s", repo, number)
	if pr {
		path = fmt.Sprintf("/repos/%s/pulls/%s", repo, number)
	}
	if _, err := c.getWithETag(ctx, path, &it, 0); err != nil {
		return t, err
	}
	if pr { // a PR's conversation comments are counted on its issue
		var iss struct {
			Comments int `json:"comments"`
		}
		if _, err := c.getWithETag(ctx, fmt.Sprintf("/repos/%s/issues/%s", repo, number), &iss, 0); err != nil {
			return t, err
		}
		it.Comments = iss.Comments
	}
	var moves, messages, legacyMessages []move
	var latestInlineAt time.Time
	var cs []comment
	page := max(1, (it.Comments+99)/100)
	if _, err := c.getWithETag(ctx, fmt.Sprintf("/repos/%s/issues/%s/comments?per_page=100&page=%d", repo, number, page), &cs, 0); err != nil {
		return t, err
	}
	for _, cm := range cs {
		message := move{id: fmt.Sprintf("comment:%d", cm.ID), who: who(cm.User), text: strings.TrimSpace(cm.Body), at: cm.CreatedAt, bot: isBot(cm.User), by: cm.User}
		moves = append(moves, message)
		messages = append(messages, message)
	}
	reviewed := false
	if pr {
		// Reviews come oldest first, with no count to jump to the last page by, and every reply in an inline thread
		// is one: read on until a short page, so the newest review and my own are seen on a busy PR.
		var rs []comment
		for page := 1; page <= reviewPages; page++ {
			var p []comment
			if _, err := c.getWithETag(ctx, fmt.Sprintf("/repos/%s/pulls/%s/reviews?per_page=100&page=%d", repo, number, page), &p, 0); err != nil {
				return t, err
			}
			if rs = append(rs, p...); len(p) < 100 {
				break
			}
		}
		for _, r := range rs {
			verb := map[string]string{"APPROVED": "批准了", "CHANGES_REQUESTED": "要求修改", "COMMENTED": "评审了"}[r.State]
			if verb == "" || r.SubmittedAt.IsZero() {
				continue
			}
			message := move{id: fmt.Sprintf("review:%d", r.ID), who: who(r.User), verb: verb, text: strings.TrimSpace(r.Body), at: r.SubmittedAt, bot: isBot(r.User), state: r.State, by: r.User}
			messages = append(messages, message)
			if strings.EqualFold(r.User.Login, me) {
				reviewed = true
			}
			if r.State == "COMMENTED" && strings.TrimSpace(r.Body) == "" {
				continue
			}
			moves = append(moves, message)
		}
		// A review can consist entirely of comments on lines. They live on the pull request's comments endpoint.
		if it.ReviewComments > 0 {
			legacyMessages = messages
			var lines []comment
			linesPath := fmt.Sprintf("/repos/%s/pulls/%s/comments?sort=created&direction=desc&per_page=100", repo, number)
			if _, err := c.getWithETag(ctx, linesPath, &lines, 0); err != nil {
				return t, err
			}
			for _, cm := range lines {
				if text := strings.TrimSpace(cm.Body); text != "" && !cm.CreatedAt.IsZero() {
					if cm.CreatedAt.After(latestInlineAt) {
						latestInlineAt = cm.CreatedAt
					}
					message := move{id: fmt.Sprintf("review-comment:%d", cm.ID), who: who(cm.User), text: text, at: cm.CreatedAt, bot: isBot(cm.User), by: cm.User}
					moves, messages = append(moves, message), append(messages, message)
				}
			}
		}
	}
	sort.SliceStable(moves, func(i, j int) bool { return moves[i].at.Before(moves[j].at) })
	t.Avatar = c.rowAvatar(moves, it.User, n, me)

	what := "issue"
	if pr {
		what = "PR"
	}
	ref := repo + "#" + number
	t.Title, t.URL = it.Title, it.HTMLURL
	if pr {
		t.HeadOID = it.Head.SHA
	}
	t.ReplyTo, t.CanReply = "评论到 "+ref+"（仓库可见的人都能看到）", !it.Locked
	t.Sender, t.Preview = it.User.String(), firstLine(it.Body)
	if !strings.HasPrefix(previousLast, messageLastPrefix) {
		previousLast = c.previousMessageLast(ctx, threadOf(n), me)
	}
	lastStamp, newestID := newestMessageLast(messages, previousLast)
	t.Last = lastStamp
	// 0.5.7 had no inline comments in its cursor. An inline reply newer than the notification
	// can be real activity that arrived during this read.
	if !latestInlineAt.IsZero() && !latestInlineAt.After(n.UpdatedAt) {
		if legacy, _ := newestMessageLast(legacyMessages, previousLast); legacy != lastStamp && !strings.Contains(legacy, `"review-comment:`) {
			t.LegacyLast = legacy
		}
	}
	var last move
	if len(moves) > 0 {
		last = moves[len(moves)-1]
		for i := len(moves) - 1; newestID != "" && i >= 0; i-- {
			if moves[i].id == newestID {
				last = moves[i]
				break
			}
		}
		t.Sender, t.Preview = last.who, strings.TrimSpace(last.verb+" "+firstLine(last.text))
	}

	switch {
	case it.Merged || it.State == "closed":
		t.Done = connector.DoneRead
	case len(moves) > 0 && strings.EqualFold(strings.TrimSuffix(last.who, " (bot)"), me):
		t.Done = connector.DoneReplied
	case n.Reason == "review_requested" && len(it.Teams) == 0 && !hasLogin(it.Reviewers, me):
		// no longer asked: reviewed (answered) or the request withdrawn
		if reviewed {
			t.Done = connector.DoneReplied
		} else {
			t.Done = connector.DoneRead
		}
	}

	t.Tier, t.Why = tierOf(n.Reason, it.User, moves)

	t.ThreadState = it.State
	if it.Merged {
		t.ThreadState = "merged"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "GitHub %s %s：%s\n状态：%s · 作者 %s", what, ref, it.Title, t.ThreadState, it.User)
	if rv := logins(it.Reviewers); rv != "" {
		fmt.Fprintf(&b, " · 等这些人 review：%s", rv)
	}
	fmt.Fprintf(&b, "\n%s\n\n描述：\n%s", it.HTMLURL, cut(strings.TrimSpace(it.Body), 1500, "（没有描述）"))
	if len(moves) > 0 {
		from := max(0, len(moves)-contextMoves)
		fmt.Fprintf(&b, "\n\n最近的评论和 review（旧的在前，共 %d 条）：", len(moves))
		for _, mv := range moves[from:] {
			fmt.Fprintf(&b, "\n\n%s %s", day(mv.at), mv.who)
			if mv.verb != "" {
				b.WriteString(" " + mv.verb)
			}
			if mv.text != "" {
				b.WriteString("：\n" + cut(mv.text, 600, ""))
			}
		}
	}
	t.Context = b.String()
	return t, nil
}

func hasLogin(us []user, login string) bool {
	for _, u := range us {
		if strings.EqualFold(u.Login, login) {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if r := []rune(s); len(r) > 140 {
		s = string(r[:140]) + "…"
	}
	return s
}

// Collect returns the recent things restored at startup and kept up to date by Watch.
func (c *Connector) Collect(context.Context) ([]connector.InboxThing, error) {
	st := &c.inbox
	st.mu.Lock()
	defer st.mu.Unlock()
	if c.dataDir != "" && !c.restoreInboxLocked() {
		return []connector.InboxThing{}, nil
	}
	// The token's write scope is checked at collect time, not only when the detail was read: an item cached or
	// restored from disk must stop offering Reply immediately after the token loses write access.
	write := c.canWrite()
	out := make([]connector.InboxThing, 0, len(st.things))
	for _, t := range st.things {
		thing := c.stamped(*t)
		thing.CanReply = thing.CanReply && write
		out = append(out, thing)
	}
	// Equal timestamps need a fixed order: the things live in a map, so without
	// a tie-break Collect could hand the same inbox rows in different orders.
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].Thread < out[j].Thread
	})
	return out, nil
}

var threadRef = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#(\d+)$`)

// Reply comments the text on the PR / issue (the user pressed send on it).
func (c *Connector) Reply(ctx context.Context, r connector.InboxReply) error {
	thread, text := r.Thread, r.Text
	m := threadRef.FindStringSubmatch(thread)
	if m == nil || !validRepo(m[1]) {
		return fmt.Errorf("%s cannot be replied to", thread)
	}
	body, _ := json.Marshal(map[string]string{"body": text})
	if _, _, err := c.request(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%s/comments", m[1], m[2]), nil, body, nil); err != nil {
		return err
	}
	n, _ := strconv.Atoi(m[2])
	c.forget(m[1], n)
	st := &c.inbox
	st.mu.Lock()
	if t := st.things[thread]; t != nil && t.Done != connector.DoneReplied {
		t.Done = connector.DoneReplied
		st.dirty = true
	}
	st.mu.Unlock()
	return nil
}

// tierOf is the tier the rules give a PR / issue notification (reason) by who made the newest move, "" when they
// cannot tell (a person's ordinary comment on my PR: the model decides).
func tierOf(reason string, author user, moves []move) (tier connector.Tier, why string) {
	var last *move
	if len(moves) > 0 {
		last = &moves[len(moves)-1]
	}
	byBot := isBot(author)
	if last != nil {
		byBot = last.bot
	}
	switch reason {
	case "review_requested":
		if isBot(author) {
			return connector.TierFYI, "规则：机器人的 PR 请你 review"
		}
		return connector.TierAction, "规则：请你 review"
	case "mention":
		if byBot {
			return connector.TierFYI, "规则：机器人 @ 了你"
		}
		return connector.TierAction, "规则：真人 @ 了你"
	case "assign":
		return connector.TierAction, "规则：分配给你"
	case "team_mention":
		return connector.TierFYI, "规则：@ 的是你所在的团队"
	case "author":
		switch {
		case last == nil:
			return "", ""
		case last.bot:
			return connector.TierFYI, "规则：机器人在你的 PR / issue 上留言"
		case last.state == "CHANGES_REQUESTED":
			return connector.TierAction, "规则：要求修改"
		case last.state == "APPROVED":
			return connector.TierFYI, "规则：批准了"
		}
	}
	return "", ""
}
