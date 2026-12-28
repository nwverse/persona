package kbtools

import (
	"context"
	"html"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// One preparation attempt, independent of any later dispatch retries.
type handoffTrace struct {
	started  time.Time
	counts   workerRecallCounts
	selected int
	outcome  string
	logged   bool
}

// BeginWorkerHandoff also accounts for dispatches excluded before shared recall.
func BeginWorkerHandoff() *handoffTrace {
	return &handoffTrace{started: time.Now(), outcome: "ineligible"}
}

// Log reports preparation, never delivery. Neither prompts nor provider errors belong here.
func (t *handoffTrace) Log(task string, logf func(string, ...any)) {
	t.logged = true
	c := t.counts
	logf("worker handoff task=%q outcome=%s merged=%d screened=%d project_denied=%d verified=%d relevant=%d ranked=%d selected=%d elapsed=%s",
		task, t.outcome, c.merged, c.screened, c.projectDenied, c.verified, c.relevant, c.ranked, t.selected, time.Since(t.started))
}

func (t *handoffTrace) emptyReason() string {
	c := t.counts
	switch {
	case c.merged == 0:
		return "empty"
	case c.screened == 0:
		return "screened_out"
	case c.verified == 0:
		return "unverified"
	case c.relevant == 0:
		return "irrelevant"
	case c.ranked == 0:
		return "ranked_out"
	default:
		return "opening_budget"
	}
}

// Reject assignments even for short or unrecognized secret formats. A policy
// mentioning a credential without a value can still use the separate title.
// i18n-ignore: sensitive field names in task instructions.
var handoffValue = lazyre.New(`(?i)(?:凭[据证]|口令|令牌|密码|密钥|验证码|token|cookie|secret|password|passwd|pwd|api[-_ ]?key|authorization)["']?\s*[:=]\s*\S|\bbearer\s+\S+`)

// Numeric identifiers can be ordinary work references. Never send one
// from the prompt. Keep phone and identity number shapes fail-closed even
// next to letters where a word-boundary check could miss them.
var handoffNumber = lazyre.New(`[0-9](?:[ .-]?[0-9]){10,}`)
var handoffPersonalNumber = lazyre.New(`(?i)(?:^|[^0-9])(?:1[3-9](?:[ .-]?[0-9]){9}|[0-9](?:[ .-]?[0-9]){16}[ .-]?[0-9x])(?:[^0-9]|$)`)

// Use complete fields only. Truncating before screening could turn a secret
// into an apparently harmless prefix. The full task stays available locally.
func taskHandoffQuery(title, prompt string) (string, string) {
	const queryBytes = 256
	title = strings.TrimSpace(title)
	if len(title) > queryBytes || strings.ContainsAny(title, "\r\n") || !memoryQueryAllowed(title) {
		return "", "title_denied"
	}
	if !utf8.ValidString(prompt) || strings.ContainsRune(prompt, 0) {
		return "", "invalid_prompt"
	}
	full := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		if r >= 0xff01 && r <= 0xff5e {
			return r - 0xfee0
		}
		return r
	}, html.UnescapeString(title+"\n"+prompt))
	if privateFactText(full) || credentialSyntax.MatchString(full) || handoffValue.MatchString(full) || handoffPersonalNumber.MatchString(full) {
		return "", "sensitive_value"
	}
	normalizedTitle, _, _ := strings.Cut(full, "\n")
	if !memoryQueryAllowed(normalizedTitle) || handoffNumber.MatchString(normalizedTitle) {
		return "", "title_denied"
	}
	goal, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	if goal != "" && len(title)+1+len(goal) <= queryBytes && !strings.HasPrefix(goal, ">") &&
		!strings.Contains(full, "<") && !handoffNumber.MatchString(full) && !credentialText(full) && memoryQueryAllowed(title+"\n"+goal) {
		return title + "\n" + goal, ""
	}
	return title, ""
}

// PrepareTaskHandoff keeps local selection independent of the short provider
// query. Only shared entries need a live grant at each send.
func (c *Component) PrepareTaskHandoff(ctx context.Context, trace *handoffTrace, local []proto.AssistantEntry, title, prompt, project, lang string, authorize func(context.Context) bool) ([]proto.AssistantEntry, func(context.Context) bool) {
	query, reason := taskHandoffQuery(title, prompt)
	if reason != "" {
		trace.outcome = reason
		return memoryapp.MergeHandoff(local), nil
	}
	shared, check := c.prepareHandoff(ctx, query, project, lang, authorize, trace)
	return memoryapp.MergeHandoff(local, shared), check
}

// Deny never changes a completed preparation trace during send-time checks.
func (t *handoffTrace) Deny(reason string) bool {
	if !t.logged {
		t.outcome = reason
	}
	return false
}

func (t *handoffTrace) Access(origin, inbox string, enabled, destination bool, visitor string) bool {
	switch {
	case origin == "":
		return t.Deny("missing_origin")
	case inbox != "":
		return t.Deny("inbox")
	case !enabled:
		return t.Deny("disabled")
	case !destination:
		return t.Deny("destination_denied")
	case visitor != "":
		return t.Deny("visitor")
	default:
		return true
	}
}

func (t *handoffTrace) Personal(allowed bool) bool {
	return allowed || t.Deny("personal_denied")
}

func (t *handoffTrace) Source(allowed bool) bool {
	return allowed || t.Deny("source_denied")
}

func (t *handoffTrace) Owner(denied, known bool) bool {
	return known && !denied || t.Deny("owner_denied")
}

func (t *handoffTrace) Space(space string, known bool) bool {
	return known && space == "" || t.Deny("space_denied")
}

func (t *handoffTrace) Role(allowed bool) bool {
	return allowed || t.Deny("role_denied")
}
