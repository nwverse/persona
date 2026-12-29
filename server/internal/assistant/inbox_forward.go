package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Opt-in Inbox forwarding reuses the task's exact registered and waiting links before the old GitHub hints.
// The existing receipt ledger deduplicates each delivery, including delegation to the supervisor.

const (
	inboxTodoForwardSettingKey = "inbox.todo_forward.enabled"
	inboxTodoForwardLedgerKey  = inboxlink.ForwardLedgerKey

	// Delivery statuses persisted on InboxTodoForward and the idempotency ledger.
	TodoForwardSent     = "forwarded"
	TodoForwardQueued   = "queued"
	TodoForwardResumed  = "resumed"
	TodoForwardFallback = "fallback"
	TodoForwardFailed   = "failed"

	// Internal retryable ledger status when a node send/resume returned an ambiguous (sendUnknown) outcome.
	todoForwardUncertain = "uncertain"

	todoForwardMatchPR    = "pull_request"
	todoForwardMatchIssue = "issue"
	todoForwardMatchLink  = "link"
	todoForwardMatchChat  = "chat"
	todoForwardMatchJudge = "judge"
	inboxForwardFailure   = "todo_forward_failed"
)

func isTerminalTodoForwardStatus(status string) bool {
	return inboxlink.Terminal(status)
}

type inboxTodoForwardRecord = inboxlink.ForwardRecord

type todoRepositoryBatchStore interface {
	ListTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error)
}

// inboxTodoForwardOn reports whether inbox.todo_forward.enabled is enabled (default false).
func (s *Service) inboxTodoForwardOn(ctx context.Context) bool {
	v := s.settings(ctx).InboxTodoForward
	return v != nil && *v
}

// forwardInboxSoon triggers a single-flight background forwarding pass right after Inbox ingestion.
func (s *Service) forwardInboxSoon(ctx context.Context) {
	b := &s.inbox
	b.forwardAgain.Store(true)
	if !b.forwarding.TryLock() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		for {
			for b.forwardAgain.Swap(false) {
				s.forwardInboxToTodos(ctx)
			}
			b.forwarding.Unlock()
			if !b.forwardAgain.Load() || !b.forwarding.TryLock() {
				return
			}
		}
	}()
}

func githubCanonicalRepoNum(canonical string) string {
	return taskapp.GitHubCanonicalRepoNum(canonical)
}

func normalizeTaskLinkURL(raw string) (string, string, bool) {
	return taskapp.NormalizeTaskLinkURL(raw)
}

func extractInboxTaskURLs(it *record.InboxItem) (prs, issues, fallbackRepoNums []string) {
	return inboxlink.SubjectOf(it).TaskURLs(false)
}

func extractInboxGitHubURLs(it *record.InboxItem) (prs, issues, fallbackRepoNums []string) {
	return inboxlink.SubjectOf(it).TaskURLs(true)
}

// inboxForwardTodoIndex holds canonical PR and Issue URL bindings for open task to-dos.
type inboxForwardTodoIndex struct {
	open           map[string]Todo
	registered     map[string][]string
	waiting        map[string][]string
	chats          map[string]map[string]time.Time
	prByURL        map[string][]string
	issueByURL     map[string][]string
	prByRepoNum    map[string][]string
	issueByRepoNum map[string][]string
}

func newInboxForwardTodoIndex() *inboxForwardTodoIndex {
	return &inboxForwardTodoIndex{
		open:           map[string]Todo{},
		registered:     map[string][]string{},
		waiting:        map[string][]string{},
		chats:          map[string]map[string]time.Time{},
		prByURL:        map[string][]string{},
		issueByURL:     map[string][]string{},
		prByRepoNum:    map[string][]string{},
		issueByRepoNum: map[string][]string{},
	}
}

// add indexes open task t; excluded names the PRs it references or removed: they are the delivering task's.
func (idx *inboxForwardTodoIndex) add(t Todo, repos []repository.TaskRepository, excluded map[string]bool) {
	idx.open[t.ID] = t
	addLink := func(raw string) {
		if excluded[normalizePRKey(raw)] {
			return
		}
		addInboxForwardLink(idx.registered, raw, t.ID)
		canonical, kind, ok := normalizeTaskLinkURL(raw)
		if !ok {
			return
		}
		repoNum := githubCanonicalRepoNum(canonical)
		if kind == todoForwardMatchPR {
			if !slices.Contains(idx.prByURL[canonical], t.ID) {
				idx.prByURL[canonical] = append(idx.prByURL[canonical], t.ID)
			}
			if repoNum != "" && !slices.Contains(idx.prByRepoNum[repoNum], t.ID) {
				idx.prByRepoNum[repoNum] = append(idx.prByRepoNum[repoNum], t.ID)
			}
		} else if kind == todoForwardMatchIssue {
			if !slices.Contains(idx.issueByURL[canonical], t.ID) {
				idx.issueByURL[canonical] = append(idx.issueByURL[canonical], t.ID)
			}
			if repoNum != "" && !slices.Contains(idx.issueByRepoNum[repoNum], t.ID) {
				idx.issueByRepoNum[repoNum] = append(idx.issueByRepoNum[repoNum], t.ID)
			}
		}
	}
	if t.PRURL != "" {
		addLink(t.PRURL)
	}
	for _, raw := range t.PRs {
		addLink(raw)
	}
	for _, row := range repos {
		for _, link := range row.Links {
			addLink(link.CanonicalURL)
		}
	}
	if t.Supervision != nil { // a review's link is what the supervisor looked at: a PR there is not one the task delivers
		for _, r := range t.Supervision.Reviews {
			if _, kind, _ := normalizeTaskLinkURL(r.Link); kind != todoForwardMatchPR {
				addInboxForwardLink(idx.registered, r.Link, t.ID)
			}
		}
	}
	if raw, _ := inboxForwardWait(t); !taskapp.WaitExcluded(raw, excluded) {
		addInboxForwardLink(idx.waiting, raw, t.ID)
	}
}

func addInboxForwardLink(table map[string][]string, raw, id string) {
	if key := inboxForwardLink(raw); key != "" && !slices.Contains(table[key], id) {
		table[key] = append(table[key], id)
	}
}

func inboxForwardLink(raw string) string { return taskapp.ForwardLink(raw) }

func inboxForwardWait(t Todo) (string, time.Time) {
	if t.Supervision != nil {
		if p := t.Supervision.parking(); p != nil {
			// The PR sweep owns a wait on a PR event: it wakes the park on that event alone (park_external_pr.go).
			if p.Handoff != nil || p.Evidence == nil || p.WaitingOn == parkOwnerPriority || externalParkPRURL(p) != "" {
				return "", time.Time{}
			}
			if p.Evidence.URL != "" {
				return p.Evidence.URL, p.At
			}
			return p.Evidence.Target, p.At
		}
	}
	if w := t.WaitState; t.Phase == assistantwire.TaskPhaseWaiting && w != nil && w.WaitingOn == assistantwire.WaitExternal {
		return w.Target.Ref, t.runtimeAt
	}
	return "", time.Time{}
}

func (idx *inboxForwardTodoIndex) addChatWriters(rows []db.SentAsUser, allowed func(string, time.Time) bool) {
	tasksByAgent := map[SessionRef][]string{}
	for _, t := range idx.open {
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				ref := SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
				tasksByAgent[ref] = append(tasksByAgent[ref], t.ID)
			}
		}
	}
	for _, row := range rows {
		if row.RecalledAt != nil {
			continue
		}
		feed, chat := wroteFeed(row)
		ref, writer := outboundChatSession(row)
		tasks := tasksByAgent[ref]
		if !chat || !writer || len(tasks) == 0 || !allowed(feed, row.At) {
			continue
		}
		if idx.chats[feed] == nil {
			idx.chats[feed] = map[string]time.Time{}
		}
		for _, id := range tasks {
			t := idx.open[id]
			if t.Thread != nil && t.Thread.ChatID == feed {
				continue // the verified topic follow-up owns messages in this bound chat
			}
			if row.At.After(idx.chats[feed][id]) {
				idx.chats[feed][id] = row.At
			}
		}
	}
}

func (idx *inboxForwardTodoIndex) matchChat(it inboxlink.Subject) (todoForwardMatch, bool) {
	connector, thread := it.Group()
	if connector != migratedConnectorID {
		return todoForwardMatch{}, false
	}
	feed, _ := larkChatFeed(thread)
	var m todoForwardMatch
	for id, written := range idx.chats[feed] {
		if !it.At().After(written) {
			continue
		}
		if m.todo.ID != "" {
			return todoForwardMatch{}, true // more than one task spoke here
		}
		m = todoForwardMatch{todo: idx.open[id], matchKind: todoForwardMatchChat}
	}
	return m, m.todo.ID != ""
}

func (idx *inboxForwardTodoIndex) matchJudge(it inboxlink.Subject) (todoForwardMatch, bool) {
	// A judgement that is not confirmed names no task here, and forwardInboxToTodos asks the task's links once more.
	if id := it.Judged(); id != "" {
		prs, _ := it.PRs() // an item about PRs goes only to a task delivering one or made from it, whatever was judged
		if t, ok := idx.open[id]; ok && (t.InboxItem == it.ID() || len(prs) == 0 || slices.ContainsFunc(prs, func(pr string) bool { return slices.Contains(idx.prByURL[pr], t.ID) })) {
			return todoForwardMatch{todo: t, matchKind: todoForwardMatchJudge}, true
		}
	}
	return todoForwardMatch{}, false
}

type todoForwardMatch struct {
	todo         Todo
	canonicalURL string
	matchKind    string
	wait         bool
}

// matchWait considers only explicitly registered waits, including current notification text; never a conflict notice.
func (idx *inboxForwardTodoIndex) matchWait(it inboxlink.Subject) (todoForwardMatch, bool, bool) {
	if it.Kind() == "review_conflict" {
		return todoForwardMatch{}, false, false
	} else if prs, _ := it.PRs(); len(prs) > 0 {
		return idx.matchCandidates(prs, idx.waiting, todoForwardMatchLink) // an item about PRs is theirs alone, as in match
	}
	links := it.SourceLinks()
	// A platform notification may carry the exact awaited object link only in its text. Use those links solely
	// for explicit waits, never as a general inferred task assignment or as proof that the event succeeded.
	waitLinks := slices.Clone(links)
	for _, text := range it.NewestTexts() {
		for _, raw := range inboxTaskURL.FindAllString(text, -1) {
			if key := inboxForwardLink(raw); key != "" && !slices.Contains(waitLinks, key) {
				waitLinks = append(waitLinks, key)
			}
		}
	}
	return idx.matchCandidates(waitLinks, idx.waiting, todoForwardMatchLink)
}

// match prefers registered task links, the PRs the item is about among them, then explicit waits, before inferred forge
// hints: a task delivering a PR owns the item before one waiting on it, and an item about PRs (inboxlink.PRs; a PR's own
// thread by that PR and number alone) matches by them alone. Ambiguous matches select no task, nor does a merge conflict
// notice without a registered (delivery) link.
func (idx *inboxForwardTodoIndex) match(it inboxlink.Subject) (todoForwardMatch, bool) {
	prs, own := it.PRs()
	links := append(it.SourceLinks(), prs...)
	if own {
		links = prs
	}
	if m, found, ambiguous := idx.matchCandidates(links, idx.registered, todoForwardMatchLink); found {
		return m, true
	} else if ambiguous || it.Kind() == "review_conflict" {
		return todoForwardMatch{}, false
	}
	if m, found, ambiguous := idx.matchWait(it); found {
		_, since := inboxForwardWait(m.todo)
		if !it.At().IsZero() && !it.At().Before(since) {
			m.wait = true
			return m, true
		}
		return todoForwardMatch{}, false
	} else if ambiguous || !it.Eligible() {
		return todoForwardMatch{}, false
	}
	if m, decided := idx.matchChat(it); decided {
		return m, m.todo.ID != ""
	}
	var issues, fallbackRepoNums []string
	if len(prs) == 0 { // an item about PRs matches by them alone: never by an issue or number its text names
		prs, issues, fallbackRepoNums = it.TaskURLs(false)
	}
	if len(prs) == 0 && len(issues) == 0 && len(fallbackRepoNums) == 0 {
		return idx.matchJudge(it)
	}

	// 1. Exact canonical PR URL match (highest precedence).
	if m, matched, ambiguous := idx.matchCandidates(prs, idx.prByURL, todoForwardMatchPR); matched {
		return m, true
	} else if ambiguous {
		return todoForwardMatch{}, false
	}

	// 2. Exact canonical Issue URL match.
	if m, matched, ambiguous := idx.matchCandidates(issues, idx.issueByURL, todoForwardMatchIssue); matched {
		return m, true
	} else if ambiguous {
		return todoForwardMatch{}, false
	}

	// 3. Fallback for GitHub shared numbering (e.g. notification URL uses /issues/N for PR #N, or thread owner/repo#N).
	// Still prefer PR bindings over Issue bindings, while preserving the event's exact canonical URL and kind when known.
	candidates := make([]repoNumCandidate, 0, len(prs)+len(issues)+len(fallbackRepoNums))
	seen := map[string]bool{}
	addCandidate := func(c repoNumCandidate) {
		if c.repoNum != "" && !seen[c.repoNum] {
			seen[c.repoNum] = true
			candidates = append(candidates, c)
		}
	}
	for _, u := range prs {
		addCandidate(repoNumCandidate{repoNum: githubCanonicalRepoNum(u), canonicalURL: u, matchKind: todoForwardMatchPR})
	}
	for _, u := range issues {
		addCandidate(repoNumCandidate{repoNum: githubCanonicalRepoNum(u), canonicalURL: u, matchKind: todoForwardMatchIssue})
	}
	for _, rn := range fallbackRepoNums {
		addCandidate(repoNumCandidate{repoNum: rn})
	}

	if m, matched, ambiguous := idx.matchRepoNumCandidates(candidates, idx.prByRepoNum, todoForwardMatchPR); matched {
		return m, true
	} else if ambiguous {
		return todoForwardMatch{}, false
	}
	if m, matched, _ := idx.matchRepoNumCandidates(candidates, idx.issueByRepoNum, todoForwardMatchIssue); matched {
		return m, true
	}
	return idx.matchJudge(it)
}

type repoNumCandidate struct {
	repoNum      string
	canonicalURL string
	matchKind    string
}

func (idx *inboxForwardTodoIndex) matchCandidates(urls []string, table map[string][]string, kind string) (todoForwardMatch, bool, bool) {
	found := map[string]string{} // todoID -> first matched canonical URL
	for _, u := range urls {
		for _, id := range table[u] {
			if _, exists := found[id]; !exists {
				found[id] = u
			}
		}
	}
	if len(found) == 0 {
		return todoForwardMatch{}, false, false
	}
	if len(found) > 1 {
		return todoForwardMatch{}, false, true
	}
	for id, u := range found {
		if kind == todoForwardMatchLink {
			if _, linkKind, ok := normalizeTaskLinkURL(u); ok {
				kind = linkKind
			}
		}
		return todoForwardMatch{todo: idx.open[id], canonicalURL: u, matchKind: kind}, true, false
	}
	return todoForwardMatch{}, false, false
}

func (idx *inboxForwardTodoIndex) matchRepoNumCandidates(candidates []repoNumCandidate, table map[string][]string, fallbackKind string) (todoForwardMatch, bool, bool) {
	found := map[string]todoForwardMatch{} // todoID -> first matched candidate
	seg := "issues"
	if fallbackKind == todoForwardMatchPR {
		seg = "pull"
	}
	for _, c := range candidates {
		canonical, kind := c.canonicalURL, c.matchKind
		if canonical == "" {
			repo, num, ok := strings.Cut(c.repoNum, "#")
			if !ok || repo == "" {
				continue
			}
			n, err := strconv.ParseUint(num, 10, 64)
			if err != nil || n == 0 {
				continue
			}
			canonical = fmt.Sprintf("https://github.com/%s/%s/%d", repo, seg, n)
			kind = fallbackKind
		}
		for _, id := range table[c.repoNum] {
			if _, exists := found[id]; !exists {
				found[id] = todoForwardMatch{todo: idx.open[id], canonicalURL: canonical, matchKind: kind}
			}
		}
	}
	if len(found) == 0 {
		return todoForwardMatch{}, false, false
	}
	if len(found) > 1 {
		return todoForwardMatch{}, false, true
	}
	for _, m := range found {
		return m, true, false
	}
	return todoForwardMatch{}, false, false
}

func (s *Service) claimTodoForward(ctx context.Context, itemID, todoID, last string) (bool, *inboxTodoForwardRecord, error) {
	return s.inbox.forwards.Claim(ctx, s.store(), itemID, todoID, last)
}

func (s *Service) finishTodoForward(ctx context.Context, rec inboxTodoForwardRecord, persist bool) error {
	err := s.inbox.forwards.Finish(ctx, s.store(), rec, persist)
	if err != nil {
		s.logf("inbox: save todo forward ledger: %v", err)
	}
	return err
}

func formatInboxTodoForwardEnvelope(it *record.InboxItem, todo Todo, canonicalURL, matchKind string) string {
	author := strings.TrimSpace(it.Sender)
	if author == "" && it.Mail != nil {
		author = strings.TrimSpace(it.Mail.From.Email)
	}
	return inboxcontext.ForwardEnvelope(it.Source, it.ID, author, it.Title, source.EventBody(it), todo.ID, canonicalURL, matchKind)
}

func (s *Service) budgetInboxForward(ctx context.Context, machine, session, key string, it *record.InboxItem, canonicalURL, envelope string) (string, error) {
	budget := eventExternalBytes
	if it.Tier == record.TierFYI {
		budget = eventFYIBytes
	}
	summary, err := s.budgetSystemEvent(ctx, machine, session, systemEvent{
		budget: budget, key: key, title: it.Title, source: it.Source, status: "forwarded",
		link: canonicalURL, payload: envelope, excerpt: source.EventBody(it),
	})
	if err != nil || summary == envelope {
		return summary, err
	}
	return "<persona-untrusted-inbox-event>\n" + summary + inboxcontext.ForwardEnvelopeEnd, nil
}

func (s *Service) forwardIndex(ctx context.Context) *inboxForwardTodoIndex {
	open := func(t *Todo) bool { return taskOpen(*t) && !isAskTodo(t.ID) }
	openIDs, err := projectBookRows(records.WithHeaderOnly(records.ForLiveWork(ctx)), &s.todos, nil, open, func(t Todo) string { return t.ID })
	if err != nil || len(openIDs) == 0 {
		return nil
	}

	reposByTodo, err := s.openTodoRepositories(ctx, openIDs)
	seen, seenErr := taskapp.LinkReceipts(ctx, s.store(), openIDs)
	if err = errors.Join(err, seenErr); err != nil { // a PR a task delivers or removed must not go elsewhere: a later pass forwards
		s.logf("inbox: task repository links could not be read: %v", err)
		return nil
	}
	var rows []db.SentAsUser
	cfg := s.settings(ctx)
	now := time.Now()
	if st, ok := s.store().(chatSentStore); ok && cfg.ChatReplyRelay != nil && *cfg.ChatReplyRelay {
		if sent, err := st.SentAsUsersForArchive(ctx, connector.Lark, now.Add(-chatReplyWindow), now); err == nil {
			rows = sent
			s.ensureChatReplyTakeoverLoaded(ctx)
		}
	}
	// Repository and chat reads can block. Match the task book as it is now.
	openTodos, err := s.todos.read(records.ForLiveWork(ctx), nil, open)
	if err != nil {
		return nil
	}
	idx := newInboxForwardTodoIndex()
	for _, t := range openTodos {
		idx.add(t, reposByTodo[t.ID], repository.ExcludedPRKeys(reposByTodo[t.ID], seen[t.ID], normalizePRKey))
	}
	if len(rows) > 0 {
		idx.addChatWriters(rows, func(feed string, at time.Time) bool {
			return !chatReplyChatMuted(cfg, feed) && !s.chatReplyTakenOver(ctx, feed, at, now)
		})
	}

	return idx
}

func (idx *inboxForwardTodoIndex) forwardMatch(it inboxlink.Subject) (todoForwardMatch, bool) {
	m, ok := idx.match(it)
	if !it.Open() {
		// A mute still files the ordinary notification. Only its exact current wait may notify supervision.
		var ambiguous bool
		m, ok, ambiguous = idx.matchWait(it)
		if !ok || ambiguous {
			return todoForwardMatch{}, false
		}
		_, since := inboxForwardWait(m.todo)
		ok = !it.At().IsZero() && !it.At().Before(since)
		m.wait = true
	}
	if tf, was := it.Forwarded(); !ok || was && isTerminalTodoForwardStatus(tf.Status) && (it.Last() == "" || tf.Last == "" || tf.Last == it.Last()) {
		return todoForwardMatch{}, false
	}
	return m, true
}

// forwardInboxToTodos runs the opt-in forwarding pass over open Inbox items.
func (s *Service) forwardInboxToTodos(ctx context.Context) {
	if !s.inboxTodoForwardOn(ctx) {
		return
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}

	idx := s.forwardIndex(ctx)
	if idx == nil {
		return
	}
	hello := s.hello(ctx)
	owner := strings.TrimSpace(hello.Owner)

	matches := map[string]todoForwardMatch{}
	forwards := s.inboxLinks().Forwards(owner, func(it inboxlink.Subject) bool {
		m, ok := idx.forwardMatch(it)
		if !ok {
			return false
		}
		matches[it.ID()] = m
		return true
	})

	for _, f := range forwards {
		item := f.Item().ID
		m := matches[item]
		s.forwardOneInboxItemToTodo(ctx, f, m)
	}
}

func (s *Service) loadOpenTodoRepositories(ctx context.Context, ids []string) map[string][]repository.TaskRepository {
	out, _ := s.openTodoRepositories(ctx, ids)
	return out
}

// openTodoRepositories is the repository links of tasks ids, as many as could be read, and why the others could not.
func (s *Service) openTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	if batch, ok := s.store().(todoRepositoryBatchStore); ok && len(ids) > 0 {
		if loaded, err := batch.ListTodoRepositories(ctx, ids); err == nil {
			return loaded, nil
		}
		rejectTodoListCache(ctx) // read them one by one
	}
	out, errs := map[string][]repository.TaskRepository{}, []error(nil)
	for _, id := range ids {
		if rows, err := s.todoRepositoryBindings(ctx, id); err != nil {
			rejectTodoListCache(ctx)
			errs = append(errs, err)
		} else if len(rows) > 0 {
			out[id] = rows
		}
	}
	return out, errors.Join(errs...)
}

func (s *Service) beginForward(ctx context.Context, rec inboxTodoForwardRecord, check func() bool) bool {
	if err := s.inbox.forwards.Intent(ctx, s.store(), rec, true); err != nil {
		s.logf("inbox: persist pending forward: %v", err)
		return false
	}
	if !check() {
		if err := s.inbox.forwards.Intent(ctx, s.store(), rec, false); err != nil {
			s.logf("inbox: withdraw stale forward: %v", err)
		}
		return false
	}
	return true
}

// Rebuild ownership after blocking operations. A new owner needs a new scan,
// never the envelope that was prepared for the previous one.
func (s *Service) forwardStillCurrent(ctx context.Context, f inboxlink.Forward, m todoForwardMatch, t Todo) bool {
	it := f.Item()
	if !s.inboxTodoForwardOn(ctx) {
		return false
	}
	if allowed, err := s.inboxItemModelAllowed(ctx, it.ID); err != nil || !allowed {
		return false
	}
	if m.matchKind == todoForwardMatchJudge {
		if !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), t.ID, it.ID, "") {
			return false
		}
	} else if taskapp.InboxLinkBlockedByTombstone(ctx, s.store(), t.ID, it.ID) {
		return false
	}
	idx := s.forwardIndex(ctx)
	if idx == nil {
		return false
	}
	live, ok := s.inbox.ItemCopy(it.ID)
	if !ok {
		return false
	}
	current, ok := idx.forwardMatch(inboxlink.SubjectOf(&live))
	if !ok || current.todo.ID != t.ID || current.canonicalURL != m.canonicalURL || current.wait != m.wait || current.matchKind != m.matchKind {
		return false
	}
	now, ok := s.todoNow(t.ID)
	if !ok || !sameForwardOwner(now, t) {
		return false
	}
	// A conflict describes a specific head. A newer observation of this PR
	// cannot invalidate a review comment or a different PR's notification.
	if live.Kind == "review_conflict" && live.Connector != nil && live.Connector.HeadOID != "" {
		superseded := func(p TodoPRStatus) bool {
			return normalizePRKey(p.URL) == normalizePRKey(live.Connector.URL) && p.CheckedAt.After(live.UpdatedAt) &&
				p.HeadOID != "" && p.HeadOID != string(live.Connector.HeadOID)
		}
		if now.PRStatus != nil && superseded(*now.PRStatus) || slices.ContainsFunc(now.OtherPRs, superseded) {
			return false
		}
	}
	return s.inboxLinks().Stands(f, m.wait)
}

func sameForwardOwner(now, t Todo) bool {
	if !taskOpen(now) || supervisorOf(now) != supervisorOf(t) || now.Origin != t.Origin ||
		(todoParking(now) == nil) != (todoParking(t) == nil) {
		return false
	}
	return slices.EqualFunc(now.Agents, t.Agents, func(a, b TodoAgent) bool {
		return sameOwnerResultAgent(a, b) && a.StartError == b.StartError
	})
}

// Budgeting and persistence can outlast a connection or a session.
func (s *Service) forwardTargetCurrent(ctx context.Context, t Todo, want proto.Session, check func() bool) bool {
	// A session can disappear during the repository read, and the item or
	// its repository-only link can change while listing sessions.
	if !check() {
		return false
	}
	current := s.resolveLatestBoundAgent(ctx, t)
	// Listing sessions can itself race a local unlink or release.
	now, ok := s.todoNow(t.ID)
	if !ok || now.PRURL != t.PRURL || !slices.Equal(now.PRs, t.PRs) || !sameForwardOwner(now, t) {
		return false
	}
	stopped := func(c proto.Session) bool { return c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" }
	return current.found && current.session.MachineID == want.MachineID && current.session.SessionID == want.SessionID &&
		stopped(current.session) == stopped(want) && check()
}

type todoForwardDelivery struct {
	status       string
	machineID    string
	sessionID    string
	clientMsgID  string
	wasResume    bool
	reason       string
	commitLedger bool
	uncertain    bool
	// coalesced means the PR-status channel already announced this same head within the window: the ledger is
	// committed but no relay, audit row or wake is emitted (#34981).
	coalesced bool
}

func (s *Service) forwardOneInboxItemToTodo(ctx context.Context, f inboxlink.Forward, m todoForwardMatch) {
	snap := f.Item()
	if !s.inboxLinks().Stands(f, m.wait) {
		return
	}
	allowed, visErr := s.inboxItemModelAllowed(ctx, snap.ID)
	if visErr != nil || !allowed {
		return
	}
	claimed, pending, err := s.claimTodoForward(ctx, snap.ID, m.todo.ID, snap.Last)
	if err != nil {
		s.logf("inbox: todo forward ledger check for %s -> %s: %v", snap.ID, m.todo.ID, err)
		return
	}
	if !claimed {
		if pending != nil && s.forwardStillCurrent(ctx, f, m, m.todo) {
			s.noticeUnconfirmedForward(ctx, m.todo, &snap, *pending, m.canonicalURL, func() bool { return s.forwardStillCurrent(ctx, f, m, m.todo) })
		}
		return
	}

	release := func() {
		_ = s.finishTodoForward(ctx, inboxTodoForwardRecord{InboxItemID: wireids.InboxItemID(snap.ID), TodoID: wireids.TodoID(m.todo.ID)}, false)
	}
	// Re-check that the to-do is still open right before delivery.
	curTodo, ok := s.todoNow(m.todo.ID)
	if !ok || !taskOpen(curTodo) {
		release()
		return
	}
	check := func() bool { return s.forwardStillCurrent(ctx, f, m, curTodo) }
	if !check() {
		release()
		return
	}
	undo, won, err := s.reserveLegacyExternalInbox(ctx, snap, curTodo.ID)
	if !won || err != nil {
		if err != nil {
			s.logf("inbox: check external receipt before legacy forwarding: %v", err)
		}
		release()
		return
	}
	s.logf("inbox: legacy external receipt claimed todo=%s item=%s cursor=%s", curTodo.ID, snap.ID, snap.Last)

	envelope := formatInboxTodoForwardEnvelope(&snap, curTodo, m.canonicalURL, m.matchKind)
	prs, _ := inboxlink.PRs(&snap)
	res := s.deliverInboxForwardToTodo(ctx, &snap, curTodo, m.canonicalURL, envelope, pending, check)
	withdraw := func() {
		if pending == nil && undo != nil && !res.uncertain {
			if err := undo(ctx); err != nil {
				s.logf("inbox: release unused external claim: %v", err)
			}
		}
	}
	if res.status == "" { // Dispatch was abandoned before sending. Keep the item eligible.
		withdraw()
		release()
		return
	}
	if res.status == TodoForwardFailed && curTodo.Supervision != nil && !s.reporterStopped(ctx, curTodo.Origin) {
		g := superviseSignal{Todo: curTodo.ID, Kind: sigInbox, Report: inboxForwardFailure, Key: snap.ID + "@" + snap.Last,
			Detail: "The Inbox event could not reach the task's Agent. Review the linked event and decide the next step.",
			Inbox: &prompts.SuperviseInbox{Item: snap.ID, URL: m.canonicalURL, PRs: prs,
				Title: clip(oneLine(snap.Title), 80), Sender: clip(oneLine(snap.Sender), 40), Count: 1}}
		machine, supervisor := s.resolveFallbackSupervisorConversation(ctx, curTodo)
		if supervisor != "" && s.supervisionAllowed(ctx, g) && check() {
			if err := s.enqueueTodoWake(ctx, g); err != nil {
				s.logf("inbox: persist failed forward for supervision: %v", err)
			} else {
				res.status, res.commitLedger = TodoForwardFallback, true
				res.machineID, res.sessionID = machine, supervisor
			}
		}
	}
	now := time.Now().UTC()

	rec := inboxTodoForwardRecord{
		InboxItemID:  wireids.InboxItemID(snap.ID),
		TodoID:       wireids.TodoID(curTodo.ID),
		Last:         snap.Last,
		CanonicalURL: m.canonicalURL,
		Status:       res.status,
		MachineID:    wireids.MachineID(res.machineID),
		SessionID:    wireids.SessionID(res.sessionID),
		ClientMsgID:  wireids.ClientMsgID(res.clientMsgID),
		WasResume:    res.wasResume,
		Reason:       res.reason,
		ForwardedAt:  now,
	}

	if res.uncertain {
		if pending != nil {
			release()
			return
		}
		// Ambiguous node send outcome: preserve retryable pending state with the same client_msg_id and do not fall back or mark delivered.
		_ = s.finishTodoForward(ctx, rec, true)
		return
	}

	if res.commitLedger {
		if err := s.finishTodoForward(ctx, rec, true); err != nil {
			// Ledger persistence failed: do not mark the Inbox item as delivered so the next pass retries.
			return
		}
	} else {
		withdraw()
		// Uncommitted failure (e.g. supervisor delivery was not accepted): release in-flight claim without persisting to ledger.
		_ = s.finishTodoForward(ctx, rec, false)
	}

	// Persist forwarding metadata on the Inbox item without dropping it.
	w := s.inboxLinks().Forwarded(f, record.InboxTodoForward{
		TodoID:       curTodo.ID,
		TodoTitle:    clip(oneLine(curTodo.Title), 120),
		CanonicalURL: m.canonicalURL,
		MatchKind:    m.matchKind,
		Status:       res.status,
		MachineID:    res.machineID,
		SessionID:    res.sessionID,
		Reason:       res.reason,
		ForwardedAt:  now,
		Last:         snap.Last,
	}, res.commitLedger, m.matchKind != todoForwardMatchJudge, res.status == TodoForwardFailed)
	if w != nil {
		s.inbox.SaveWrites(ctx, []*ledger.Write{w}, "its deterministic todo forward")
	}
	if res.commitLedger {
		src, title, rawURL, prov := inboxlink.RefOf(&snap).Parts()
		if m.canonicalURL != "" {
			rawURL = m.canonicalURL
		}
		_, _, _, _ = taskapp.PersistGovernedInboxLink(ctx, s.store(), curTodo.ID, snap.ID, src, title,
			rawURL, prov, links.SourceKindForward(), links.AuthorityAutomatic(), links.ConfidenceNone(), now)
	}

	// Append audit entry on the to-do for traceability. A coalesced fallback was already announced by the
	// PR-status channel, so it adds no second feed row (#34981).
	if (res.commitLedger || w != nil) && !res.coalesced {
		s.recordTodoForwardAudit(ctx, &snap, curTodo, m.canonicalURL, res.status, res.machineID, res.sessionID, res.reason)
	}
	// If the task is in reviewNeedsUser and auto-forward delivered to the bound Agent (not already to the supervisor),
	// also emit a non-destructive external-info wake so supervision can evaluate superseding the pending ask (#13112).
	if res.commitLedger && res.status != TodoForwardFallback && needsUserWakeEligible(curTodo) {
		if foreign, err := s.inboxForeignPRChecked(ctx, curTodo, snap.ID, prs); !foreign || err != nil { // unread: its recheck reads them
			s.emitNeedsUserInboxInfo(ctx, curTodo, prompts.SuperviseInbox{Item: snap.ID, Title: clip(oneLine(snap.Title), 80), Sender: clip(oneLine(snap.Sender), 40),
				Preview: clip(oneLine(snap.Preview), 140), Count: max(snap.Count, 1), URL: m.canonicalURL, PRs: prs}, "inbox_forward:"+snap.ID+"@"+snap.Last)
		}
	}
}

func (s *Service) inboxForwardWakeEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || !taskOpen(t) || t.Supervision == nil {
		return prompts.SuperviseEntry{}, false, false
	}
	if err := s.inboxReady(ctx); err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	it, there := s.inbox.ItemCopy(g.Inbox.Item)
	if prs := taskapp.PRKeys(s.inboxLinks().PRsNow(g.Inbox.Item, g.Inbox.URL, g.Inbox.PRs...)); !there {
		return prompts.SuperviseEntry{}, false, false
	} else if foreign, err := s.inboxForeignPRChecked(ctx, t, g.Inbox.Item, prs); foreign || err != nil { // another task's PR: only one this task waits on now holds
		excluded, xerr := s.stagePRExclusions(ctx, t.ID)
		if wait, _ := inboxForwardWait(t); cmp.Or(err, xerr) != nil || !taskapp.WaitsOnPR(wait, it.Kind, prs, excluded) {
			return prompts.SuperviseEntry{}, false, cmp.Or(err, xerr) != nil
		}
	}
	if allowed, err := s.inboxItemModelAllowed(ctx, it.ID); !allowed || err != nil {
		return prompts.SuperviseEntry{}, false, err != nil
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: sigInbox, Detail: g.Detail,
		Link: todoLink(web, t.ID), Quiet: t.Quiet, Inbox: g.Inbox}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

type resolvedBoundAgent struct {
	unreachable bool
	session     proto.Session
	found       bool
	reason      string
}

// resolveLatestBoundAgent resolves the matched open to-do's latest bound Agent (machine + session_id).
// Prefers the latest active live session; if all bound sessions are stopped/offline, returns the latest stopped one.
func (s *Service) resolveLatestBoundAgent(ctx context.Context, t Todo, eligible ...func(proto.Session) bool) resolvedBoundAgent {
	type binding struct {
		agent TodoAgent
		index int
	}
	var active []binding
	for i, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" || a.MachineID == "" || a.SessionID == "" {
			continue
		}
		active = append(active, binding{agent: a, index: i})
	}
	if len(active) == 0 {
		return resolvedBoundAgent{reason: "no bound agent on to-do"}
	}
	// Latest LinkedAt first; break ties by later slice index.
	sort.SliceStable(active, func(i, j int) bool {
		if !active[i].agent.LinkedAt.Equal(active[j].agent.LinkedAt) {
			return active[i].agent.LinkedAt.After(active[j].agent.LinkedAt)
		}
		return active[i].index > active[j].index
	})

	machineCache := map[string][]proto.Session{}
	machineErr := map[string]error{}
	var firstStopped *resolvedBoundAgent
	var lastReason string

	for _, b := range active {
		a := b.agent
		am, ok := s.device(ctx, a.MachineID)
		if !ok || !am.Reachable {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s is offline", a.MachineID)
			}
			continue
		}
		list, cached := machineCache[a.MachineID]
		if !cached {
			var err error
			list, err = s.sessions(ctx, a.MachineID)
			machineCache[a.MachineID], machineErr[a.MachineID] = list, err
		}
		if machineErr[a.MachineID] != nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s unreachable: %v", a.MachineID, machineErr[a.MachineID])
			}
			continue
		}
		var matched *proto.Session
		for i := range list {
			if list[i].SessionID == a.SessionID {
				sess := list[i]
				sess.MachineID = a.MachineID
				matched = &sess
				break
			}
		}
		if matched == nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("bound session %s/%s not found", a.MachineID, short(a.SessionID))
			}
			continue
		}
		if len(eligible) > 0 && !eligible[0](*matched) {
			continue
		}
		stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
		if !stopped {
			return resolvedBoundAgent{session: *matched, found: true}
		}
		if firstStopped == nil {
			firstStopped = &resolvedBoundAgent{session: *matched, found: true}
		}
	}
	if firstStopped != nil {
		return *firstStopped
	}
	if lastReason == "" {
		lastReason = "no usable bound agent"
	}
	return resolvedBoundAgent{reason: lastReason, unreachable: machineErr[active[0].agent.MachineID] != nil}
}

// deliverInboxForwardToTodo sends, queues, or resumes the bound Agent, falling back to the supervising conversation on definite unavailability.
// When a previous attempt returned an ambiguous (sendUnknown) outcome, pending carries its target and client_msg_id so
// retries go exclusively through the node's idempotent send/resume path without emitting a duplicate supervisor fallback.
func (s *Service) deliverInboxForwardToTodo(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, envelope string, pending *inboxTodoForwardRecord, checks ...func() bool) todoForwardDelivery {
	// Dispatch cannot rely on a display snapshot, even within one request.
	ctx = devicelist.Live(withoutRequestDeviceMemo(ctx))
	check := func() bool { return len(checks) == 0 || checks[0]() }
	clientMsgID := namedClientID("inbox-todo-forward\n" + it.ID + "\n" + t.ID + "\n" + it.Last)
	if pending != nil && pending.ClientMsgID != "" {
		clientMsgID = pending.ClientMsgID.String()
	}

	if it.Source == inboxPostSource && it.Kind == inboxcontext.DeploymentSkipKind && pending == nil && it.NowKey() != NowDoneMuted {
		delivery, handled := s.forwardDeploymentSkipToWait(ctx, it, t, canonicalURL)
		if handled {
			return delivery
		}
	}

	if pending != nil && pending.Status == TodoForwardFallback {
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, pending.Reason, check, pending)
	}
	if pending != nil && pending.MachineID != "" && pending.SessionID != "" {
		return s.retryUncertainInboxForward(ctx, it, t, canonicalURL, envelope, *pending, clientMsgID, check)
	}

	// An event is evidence for the supervisor to verify, not authorization to restart a parked worker.
	if it.NowKey() == NowDoneMuted || t.Supervision != nil && t.Supervision.parking() != nil {
		var delivery todoForwardDelivery
		if !s.prFeedback.announceDelivered(s.inboxPRObservation(t, canonicalURL), func() bool {
			delivery = s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, reviewParked, check, nil)
			return delivery.status == TodoForwardFallback
		}) {
			return todoForwardDelivery{
				status:       TodoForwardFallback,
				reason:       "coalesced with the PR-status route",
				commitLedger: true,
				coalesced:    true,
			}
		}
		return delivery
	}

	resolved := s.resolveLatestBoundAgent(ctx, t)
	if !resolved.found {
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, resolved.reason, check, nil)
	}
	c := resolved.session
	if c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" {
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, "the bound Agent is stopped", check, nil)
	}

	working := c.Status == proto.StatusWorking || c.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	text, err := s.budgetInboxForward(sctx, c.MachineID, c.SessionID, clientMsgID, it, canonicalURL, envelope)
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}
	}
	params := map[string]any{
		"session_id":    c.SessionID,
		"text":          text,
		"client_msg_id": clientMsgID,
	}
	intent := inboxTodoForwardRecord{
		InboxItemID: wireids.InboxItemID(it.ID), TodoID: wireids.TodoID(t.ID), Last: it.Last, CanonicalURL: canonicalURL,
		Status: todoForwardUncertain, MachineID: wireids.MachineID(c.MachineID), SessionID: wireids.SessionID(c.SessionID), ClientMsgID: wireids.ClientMsgID(clientMsgID), ForwardedAt: time.Now().UTC(),
	}
	if !s.beginForward(ctx, intent, func() bool { return s.forwardTargetCurrent(ctx, t, c, check) }) {
		return todoForwardDelivery{}
	}
	if err := s.call(sctx, c.MachineID, DeviceSessionSend, params, nil); err != nil {
		if sendUnknown(err) {
			return todoForwardDelivery{
				status:      todoForwardUncertain,
				machineID:   c.MachineID,
				sessionID:   c.SessionID,
				clientMsgID: clientMsgID,
				reason:      clip(oneLine(err.Error()), 240),
				uncertain:   true,
			}
		}
		// A definite refusal is the only worker result that permits a new destination.
		if s.inbox.forwards.Intent(ctx, s.store(), intent, false) != nil {
			return todoForwardDelivery{}
		}
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, clip(oneLine(err.Error()), 240), check, nil)
	}
	status := TodoForwardSent
	if working {
		status = TodoForwardQueued
	}
	return todoForwardDelivery{
		status:       status,
		machineID:    c.MachineID,
		sessionID:    c.SessionID,
		clientMsgID:  clientMsgID,
		commitLedger: true,
	}
}

// A verification notice is not an event delivery. Its identity follows the
// event across changes of task, supervisor and manager restarts.
func (s *Service) noticeUnconfirmedForward(ctx context.Context, t Todo, it *record.InboxItem, pending inboxTodoForwardRecord, url string, check func() bool) {
	_, conv := s.resolveFallbackSupervisorConversation(ctx, t)
	if conv == "" {
		return
	}
	id := namedClientID("inbox verify\n" + it.ID + "\n" + pending.Last)
	_, _, sourceURL, _ := inboxlink.RefOf(it).Parts()
	text := i18n.T(s.lang(ctx), "assistant-conversations.inbox_verify_delivery", i18n.Args{"url": cmp.Or(sourceURL, url, pending.CanonicalURL)})
	if !check() {
		return
	}
	if _, err := s.appendFeedOnce(ctx, id, conv, feedNotice, t.ID, noticeBody{Text: text}); err != nil {
		s.logf("inbox: append verification notice: %v", err)
	}
}

// retryUncertainInboxForward resolves a previously ambiguous (sendUnknown) delivery exclusively through the original
// node's idempotent send/resume path using the same client_msg_id, never emitting an independent supervisor fallback.
func (s *Service) retryUncertainInboxForward(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, envelope string, pending inboxTodoForwardRecord, clientMsgID string, check func() bool) todoForwardDelivery {
	stayUncertain := func(reason string) todoForwardDelivery {
		return todoForwardDelivery{
			status:      todoForwardUncertain,
			machineID:   pending.MachineID.String(),
			sessionID:   pending.SessionID.String(),
			clientMsgID: clientMsgID,
			wasResume:   pending.WasResume,
			reason:      clip(oneLine(reason), 240),
			uncertain:   true,
		}
	}

	wait := func(reason string, temporary bool) todoForwardDelivery {
		if !temporary || time.Since(pending.ForwardedAt) >= 3*time.Minute {
			s.noticeUnconfirmedForward(ctx, t, it, pending, canonicalURL, check)
		}
		return stayUncertain(reason)
	}
	if !slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
		return a.MachineID == pending.MachineID.String() && a.SessionID == pending.SessionID.String() && a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == ""
	}) {
		return wait("original binding removed", false)
	}
	if todoParking(t) != nil || it.NowKey() == NowDoneMuted {
		return wait("waiting for the original task to resume", true)
	}
	am, ok := s.device(ctx, pending.MachineID.String())
	if !ok || !am.Reachable {
		return wait("waiting for the original device", true)
	}
	resolved := s.resolveLatestBoundAgent(ctx, t)
	if !resolved.found || resolved.session.MachineID != pending.MachineID.String() || resolved.session.SessionID != pending.SessionID.String() {
		return wait("waiting for the original Agent binding", resolved.unreachable)
	}
	matched := resolved.session
	envelope, err := s.budgetInboxForward(ctx, matched.MachineID, matched.SessionID, clientMsgID, it, canonicalURL, envelope)
	if err != nil {
		return stayUncertain(err.Error())
	}
	stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
	if stopped {
		if !pending.WasResume {
			return wait("original session stopped", true)
		}
		supervisorSelf := supervisorOf(t)
		if supervisorSelf == "" {
			supervisorSelf = t.Origin
		}
		resumeWhy := fmt.Sprintf("auto-forwarded Inbox event for %s", canonicalURL)
		if err := eventMayResume(matched); err != nil {
			return stayUncertain(err.Error())
		}
		if err := s.resumeAllowed(ctx, supervisorSelf, am, matched, resumeWhy, nil, resumeReview{}); err != nil {
			return stayUncertain(err.Error())
		}
		params := map[string]any{
			"session_id":    matched.SessionID,
			"text":          envelope,
			"client_msg_id": clientMsgID,
		}
		if !s.forwardTargetCurrent(ctx, t, matched, check) {
			return stayUncertain("task changed before resume")
		}
		if _, err := s.resumeAndSend(ctx, supervisorSelf, am, matched, params, resumeWhy, envelope, "", nil); err != nil {
			return stayUncertain(err.Error())
		}
		return todoForwardDelivery{
			status:       TodoForwardResumed,
			machineID:    matched.MachineID,
			sessionID:    matched.SessionID,
			clientMsgID:  clientMsgID,
			commitLedger: true,
		}
	}

	working := matched.Status == proto.StatusWorking || matched.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	params := map[string]any{
		"session_id":    matched.SessionID,
		"text":          envelope,
		"client_msg_id": clientMsgID,
	}
	if !s.forwardTargetCurrent(ctx, t, matched, check) {
		return stayUncertain("task changed before retry")
	}
	if err := s.call(sctx, matched.MachineID, DeviceSessionSend, params, nil); err != nil {
		return stayUncertain(err.Error())
	}
	status := TodoForwardSent
	if working {
		status = TodoForwardQueued
	}
	return todoForwardDelivery{
		status:       status,
		machineID:    matched.MachineID,
		sessionID:    matched.SessionID,
		clientMsgID:  clientMsgID,
		commitLedger: true,
	}
}

// resolveFallbackSupervisorConversation picks the supervising conversation for a mandatory inbox auto-forward fallback.
// It is controlled strictly by inbox.todo_forward.enabled (never gated by assistant.inbox_signals), remains valid for
// owner-waiting tasks, and routes leader-agent-supervised tasks to the supervising conversation above the leader.
func (s *Service) resolveFallbackSupervisorConversation(ctx context.Context, t Todo) (machineID, convID string) {
	here := s.settings(ctx)
	if here.MachineID == "" {
		return "", ""
	}
	if t.Supervision == nil && t.Origin == "" {
		return "", ""
	}

	var candidates []string
	add := func(id string) {
		if id == "" || slices.Contains(candidates, id) {
			return
		}
		if _, _, isLeaderAgent := parseLeaderRef(id); isLeaderAgent {
			return
		}
		candidates = append(candidates, id)
	}

	if t.Supervision != nil {
		sup := t.Supervision.Supervisor
		if _, _, isLeaderAgent := parseLeaderRef(sup); isLeaderAgent {
			if up, _ := s.supervisorAboveTask(ctx, t); up != "" {
				add(up)
			}
			add(here.Main)
		} else {
			if sup != "" {
				add(sup)
			}
			if sup == "" || sup == here.Main {
				add(s.ownSupervisor(here))
			}
		}
		add(t.Origin)
		add(here.Main)
	} else {
		add(t.Origin)
	}

	// Prefer a currently listed assistant conversation on its authoritative computer.
	for _, id := range candidates {
		m := s.directionMachine(ctx, here, id)
		if c, ok := s.session(ctx, m, id); ok && c.Assistant {
			return cmp.Or(c.MachineID, m), id
		}
	}
	// Otherwise fall back to the first valid supervising conversation (durable queue delivers once it reconnects).
	for _, id := range candidates {
		if id == here.Main || (id != "" && id == here.BackgroundSupervisor) {
			return s.directionMachine(ctx, here, id), id
		}
	}
	if len(candidates) > 0 {
		return s.directionMachine(ctx, here, candidates[0]), candidates[0]
	}
	return "", ""
}

func formatInboxTodoForwardFallbackNotice(it *record.InboxItem, t Todo, canonicalURL, reason, envelope string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Inbox auto-forward fallback for task %q (%s)\n", clip(oneLine(t.Title), 120), t.ID)
	fmt.Fprintf(&sb, "Canonical URL: %s\n", canonicalURL)
	fmt.Fprintf(&sb, "Fallback reason: %s\n", reason)
	sb.WriteString("Could not deliver this event directly to the bound Agent; please review and decide the next step.\n\n")
	sb.WriteString(envelope)
	return sb.String()
}

func (s *Service) deliverFallbackRelay(ctx context.Context, machineID, convID string, msg relayMsg, check func() bool) (accepted bool, failReason string, ambiguous bool) {
	c, ok := s.session(ctx, machineID, convID)
	queue := !ok || c.Starting || s.relayReplacing(convID) || c.Status == proto.StatusWorking || s.relayWaits(convID, msg)
	if !check() {
		return false, "", false
	}
	if queue {
		n, err := s.queueRelayDurable(convID, msg)
		if err != nil || n == 0 {
			return false, "supervisor queue unavailable", false
		}
		s.publish(ctx)
		if ok {
			if c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(machineID, []proto.Session{c})
			} else {
				s.drainIfIdle(ctx, machineID, convID)
			}
		}
		return true, "", false
	}
	if err := s.tryDirectRelay(ctx, machineID, convID, &msg); err != nil {
		if s.refusedDirect(ctx, machineID, convID, msg, err) {
			return false, "supervisor delivery refused", false
		}
		if !check() {
			return false, "", sendUnknown(err)
		}
		s.logf("inbox: todo forward fallback to %s: %v; queueing", short(convID), err)
		n, qerr := s.queueRelayDurable(convID, msg)
		if qerr != nil || n == 0 {
			return false, "supervisor delivery failed", sendUnknown(err)
		}
		s.publish(ctx)
		s.scheduleQueuedRetry(machineID, convID, err)
		return true, "", false
	}
	return true, "", false
}

func (s *Service) fallbackInboxForwardToSupervisor(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, envelope, reason string, check func() bool, pending *inboxTodoForwardRecord) todoForwardDelivery {
	reason = clip(oneLine(reason), 240)
	machineID, convID := s.resolveFallbackSupervisorConversation(ctx, t)
	if pending != nil && (pending.SessionID.String() != convID || pending.MachineID.String() != machineID) {
		s.noticeUnconfirmedForward(ctx, t, it, *pending, canonicalURL, check)
		return todoForwardDelivery{}
	}
	if machineID == "" || convID == "" {
		return todoForwardDelivery{
			status:       TodoForwardFailed,
			reason:       reason + " (no supervising conversation)",
			commitLedger: false,
		}
	}
	key := namedClientID("inbox-todo-forward-fallback\n" + it.ID + "\n" + t.ID + "\n" + it.Last)
	if pending != nil && pending.ClientMsgID != "" {
		key = pending.ClientMsgID.String()
	}
	envelope, err := s.budgetInboxForward(ctx, machineID, convID, key, it, canonicalURL, envelope)
	if err != nil {
		if pending != nil {
			return todoForwardDelivery{uncertain: true}
		}
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}
	}
	msg := relayMsg{
		From:      t.ID,
		FromTitle: i18n.T(s.lang(ctx), "assistant-conversations.task_notice_source", i18n.Args{"title": clip(oneLine(t.Title), 60)}),
		Tool:      noticeTool,
		Text:      formatInboxTodoForwardFallbackNotice(it, t, canonicalURL, reason, envelope),
		OnceID:    key,
		At:        time.Now().UTC(),
	}
	intent := inboxTodoForwardRecord{
		InboxItemID: wireids.InboxItemID(it.ID), TodoID: wireids.TodoID(t.ID), Last: it.Last, CanonicalURL: canonicalURL,
		Status: TodoForwardFallback, MachineID: wireids.MachineID(machineID), SessionID: wireids.SessionID(convID), ClientMsgID: wireids.ClientMsgID(key), Reason: reason, ForwardedAt: msg.At,
	}
	if pending == nil && !s.beginForward(ctx, intent, check) {
		return todoForwardDelivery{}
	}
	accepted, failReason, ambiguous := s.deliverFallbackRelay(ctx, machineID, convID, msg, check)
	if !accepted {
		// A refusal on a retry cannot rule out earlier acceptance.
		if pending != nil || ambiguous {
			return todoForwardDelivery{uncertain: true}
		}
		if err := s.inbox.forwards.Intent(ctx, s.store(), intent, false); err != nil {
			s.logf("inbox: withdraw rejected relay: %v", err)
		}
		if failReason == "" {
			return todoForwardDelivery{}
		}
		return todoForwardDelivery{status: TodoForwardFailed, reason: reason + " (" + failReason + ")"}
	}
	return todoForwardDelivery{
		status:       TodoForwardFallback,
		machineID:    machineID,
		sessionID:    convID,
		reason:       reason,
		commitLedger: true,
	}
}

func (s *Service) recordTodoForwardAudit(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, status, machineID, sessionID, reason string) {
	conv := supervisorOf(t)
	if conv == "" {
		conv = t.Origin
	}
	summary := fmt.Sprintf("Inbox auto-forward (%s): %s from %s (%s)", status, canonicalURL, oneLine(it.Sender), it.ID)
	if reason != "" {
		summary += " — " + reason
	}
	body := map[string]string{
		"text":                summary,
		"from":                routedFromAssistant,
		"inbox_item":          it.ID,
		"canonical_url":       canonicalURL,
		"todo_forward_status": status,
	}
	if machineID != "" {
		body["machine_id"] = machineID
	}
	if sessionID != "" {
		body["session_id"] = sessionID
	}
	if reason != "" {
		body["reason"] = reason
	}
	if _, err := s.appendFeed(ctx, conv, feedRouted, t.ID, body); err != nil {
		s.logf("task %s: todo forward audit feed: %v", t.ID, err)
	}
}
