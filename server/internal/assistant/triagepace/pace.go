package triagepace

import (
	"hash/maphash"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The tiers and item kinds the rules read, as the Inbox writes them (TierAction…, KindDM…).
const (
	tierAction  = "action"
	tierFYI     = "fyi"
	tierNoise   = "noise"
	kindDM      = "dm"
	kindMention = "mention"
	kindGroup   = "group"
	kindBot     = "bot"
)

// maxLines is how many of a conversation's newest lines an item's last sort remembers: a line older than that is
// taken as seen (an edit that far back is not looked at).
const maxLines = 1024

// clock is where the pacing reads the time: the wall clock unless a test set its own (SetClock).
var clock atomic.Pointer[func() time.Time]

// Now is the time as the pacing reads it: what the Inbox passes to the Book, so a test can drive the cooldowns and
// backoffs of a whole Service with a clock of its own.
func Now() time.Time {
	if f := clock.Load(); f != nil {
		return (*f)()
	}
	return time.Now()
}

// SetClock makes Now answer now (nil: the wall clock) until restore is called. For tests; the clock is the package's,
// so a test that sets it must not run in parallel with another that drives an Inbox.
func SetClock(now func() time.Time) (restore func()) {
	var prev *func() time.Time
	if now == nil {
		prev = clock.Swap(nil)
	} else {
		prev = clock.Swap(&now)
	}
	return func() { clock.Store(prev) }
}

// Book is the Inbox's memory of its asks to the triage model: each item's last sort (when, which of its
// conversation's lines it covered, which @ of the owner), the backoff of the rule-tiered retries, the failures of
// held-back new items and of external routing events, and how far a grouping model read each group conversation. Its
// zero value is ready, and it is safe for concurrent use; callers holding the Inbox's own lock may call it. Its maps
// are bounded (bounded): forgetting an id only makes the Inbox ask sooner. What it learns from a change to an item
// comes in through a commit (Sort, Keep, Admitted) the Inbox runs once the item's row is saved, never before: a change
// whose row failed is undone, and the Book must not hold it as seen.
type Book struct {
	mu     sync.Mutex
	sorts  bounded[sorting]
	held   bounded[hold]
	routed bounded[hold]
	groups bounded[readTo]
	ruled  hold
	jitter func() float64 // in [0, 1): math/rand/v2 unless a test pins it
}

// sorting is an item's last committed sort: when the model sorted it (zero: none since the hub started, only rules),
// the hashes of the conversation's lines the sort covered, in their order, and the position of the Lark @ of the owner
// it covered ("" none).
type sorting struct {
	at      time.Time
	lines   []uint64
	mention string
}

// hold is a run of failures: how many in a row, until when the next try waits, the stage they happened in, and the
// last one's state and words.
type hold struct {
	fails             int
	until             time.Time
	stage, state, why string
}

// draw is a jitter in [0, 1). Under b.mu.
func (b *Book) draw() float64 {
	if b.jitter != nil {
		return b.jitter()
	}
	return rand.Float64()
}

// Move is an item's newest activity as the rules read it without a model. Build it with NewMove and its setters.
type Move struct {
	kind, text, context, last, sorted string
	lark                              *assistantwire.InboxLark
	direct, ruleless, pending, rules  bool
	rule, grade                       string
}

// NewMove reads an item's newest activity: kind is the item's (dm, mention, group, bot, mail, doc or a connector's own),
// text its newest move in a line (Preview), context its conversation as text, last its newest position and sorted the
// position last sorted (TriagedAt; "" never).
func NewMove(kind, text, context, last, sorted string) Move {
	return Move{kind: kind, text: text, context: context, last: last, sorted: sorted, direct: kind == kindDM}
}

// Lark is m with the item's Lark details (nil for any other source).
func (m Move) Lark(lark *assistantwire.InboxLark) Move { m.lark = lark; return m }

// MailDirect is m for a mail addressed to the owner when direct.
func (m Move) MailDirect(direct bool) Move { m.direct = m.direct || direct; return m }

// Rule is m with the tier the rules give the item (the Inbox's ruleTier); ruleless says its connector gave no rule tier
// of its own, so what the hub would fall back to is no rule here.
func (m Move) Rule(rule string, ruleless bool) Move { m.rule, m.ruleless = rule, ruleless; return m }

// Pending is m for an item a rule tier stands in for because a model call on it failed (RuleOf): what it holds is not
// sorted yet, so nothing of it is kept by rule.
func (m Move) Pending(pending bool) Move { m.pending = pending; return m }

// Graded is m for an item whose grade is tier (its Tier), sorted under triage rules of the owner's own when rules (the
// item's Rules or inbox.rules): those are the model's to weigh, so such an item is never kept by rule, nor is one in
// "Needs you" (a teammate's "done, nothing for you" is the model's to downgrade it on).
func (m Move) Graded(tier string, rules bool) Move { m.grade, m.rules = tier, rules; return m }

// mention is the position of the Lark @ of the owner m carries ("" none).
func (m Move) mention() string {
	if m.lark == nil || !m.lark.AtMe {
		return ""
	}
	return m.lark.MentionPosition
}

// atOwner says the newest activity @s the owner. A Lark item keeps at_me while it is open, so its @ counts as old only
// when its position is provably sorted already: the position last sorted, one a committed sort or keep covered
// (covered), or a decimal one not after the position last sorted. An empty or unreadable position counts as new. Any
// other source's rule tier action is an @ (a document or moment mention, a connector's rule such as "a human
// @-mentions you"), as is a connector's kind mention.
func (m Move) atOwner(covered string) bool {
	if m.lark == nil {
		return !m.direct && !m.ruleless && m.rule == tierAction || m.kind == kindMention
	}
	at := m.lark.MentionPosition
	old := at != "" && m.sorted != "" && (at == m.sorted || at == covered ||
		decimal(at) && decimal(m.sorted) && !inboxcontext.PositionAfter(at, m.sorted))
	return m.lark.AtMe && !old
}

// keepable says the rules can keep the item's grade: a group chat whose own rules grade this activity FYI or noise,
// and not an @all (it is sent to everyone, so the model is asked as before), a connector's mention, an item in "Needs
// you" or one under the owner's own triage rules (Graded).
func (m Move) keepable() bool {
	if m.rules || m.grade == tierAction {
		return false
	}
	rule := m.rule
	if m.lark != nil { // the hub's Lark rules: a group's message is FYI, a bot's noise
		switch {
		case !m.lark.IsGroup, m.lark.AtAll:
			return false
		case m.kind == kindBot:
			rule = tierNoise
		default:
			rule = tierFYI
		}
	} else if m.kind != kindGroup || m.ruleless {
		return false
	}
	return rule == tierFYI || rule == tierNoise
}

func decimal(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

// What a Step does.
const (
	stepAsk = iota
	stepKeep
	stepWait
)

// Step is what a triage pass does about an item whose newest activity the model has not sorted: ask the model now,
// keep the item's grade by rule with no model call, or wait out the cooldown (a later pass asks).
type Step struct {
	do  int8
	why string
}

// Asks says the model sorts the item in this pass.
func (s Step) Asks() bool { return s.do == stepAsk }

// Keeps says the item keeps its grade by rule: its newest activity counts as sorted, and no model is asked.
func (s Step) Keeps() bool { return s.do == stepKeep }

// Waits says the item stays as it is until a pass after the cooldown.
func (s Step) Waits() bool { return s.do == stepWait }

// Why is the reason, for logs and tests: first (never sorted), unpaced (a zero cooldown), direct, mention, named (the
// owner's name or an alias), reply (to or under the owner's own message), group (kept by rule), cooldown, or due.
func (s Step) Why() string { return s.why }

// Triage is the step for item id whose newest activity m the model has not sorted. owner is the owner's name and
// aliases (NamesOwner), looked for in every line that came since the item's last committed sort, not only the newest;
// cooldown is the shortest wait between two model sorts of one item (Cooldown), counted from the last committed one. A
// zero cooldown paces nothing: every change is asked about, and nothing is kept by rule. Triage only decides: a step
// that keeps the grade is recorded by Keep's commit once the item's row is saved, an answer by Sort's.
func (b *Book) Triage(id string, m Move, owner []string, cooldown time.Duration, now time.Time) Step {
	b.mu.Lock()
	last, _ := b.sorts.get(id)
	b.mu.Unlock()
	fresh := since(m.context, last.lines)
	switch {
	case m.sorted == "":
		return Step{stepAsk, "first"}
	case cooldown <= 0:
		return Step{stepAsk, "unpaced"}
	case m.direct:
		return Step{stepAsk, "direct"}
	case m.atOwner(last.mention):
		return Step{stepAsk, "mention"}
	case NamesOwner(m.text, owner) || NamesOwner(fresh, owner):
		return Step{stepAsk, "named"}
	case inboxcontext.AddressesOwner(m.context, fresh):
		return Step{stepAsk, "reply"}
	case m.keepable() && !m.pending:
		return Step{stepKeep, "group"}
	case !last.at.IsZero() && now.Before(last.at.Add(cooldown)):
		return Step{stepWait, "cooldown"}
	}
	return Step{stepAsk, "due"}
}

// Sorted records that the model sorted item id at now and its answer was committed: context is the conversation the
// model was given. The item's next sort waits the cooldown from now, and only lines not in context are new to it. A
// failed, slow, held or discarded call records nothing, so what it was about is still new to the next pass.
func (b *Book) Sorted(id, context string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sorts.put(id, sorting{at: now, lines: hashLines(context)})
}

// Sort is the commit of the model's answer about item id, given the conversation seen and the item's Lark details
// (nil for another source) as they were when it asked: run once the item's row is saved, it records the sort at the
// time it runs (Sorted) and the @ of the owner it covered. Taken under the Inbox's lock, it reads lark there.
func (b *Book) Sort(id, seen string, lark *assistantwire.InboxLark) (commit func()) {
	mention := NewMove("", "", "", "", "").Lark(lark).mention()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.sorts.put(id, sorting{at: Now(), lines: hashLines(seen), mention: mention})
	}
}

// Keep is the commit of a step that keeps item id's grade by rule (Triage) for its activity m: run once the item's row
// is saved, it counts m's conversation as covered and m's @ as seen; the cooldown still counts from the last model sort.
func (b *Book) Keep(id string, m Move) (commit func()) {
	lines, mention := hashLines(m.context), m.mention()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		last, _ := b.sorts.get(id)
		b.sorts.put(id, sorting{at: last.at, lines: lines, mention: mention})
	}
}

// Forget drops what the Book holds about item id (the Inbox let it go): its sort and its admission backoff.
func (b *Book) Forget(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sorts.del(id)
	b.held.del(id)
}

var lineSeed = maphash.MakeSeed()

// lines is context's newest maxLines lines that say something.
func lines(context string) []string {
	all := strings.Split(context, "\n")
	out := make([]string, 0, len(all))
	for _, l := range all[max(len(all)-maxLines, 0):] {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// hashLines is the hashes of context's lines (lines), in their order.
func hashLines(context string) []uint64 {
	ls := lines(context)
	out := make([]uint64, len(ls))
	for i, l := range ls {
		out[i] = maphash.String(lineSeed, l)
	}
	return out
}

// since is the lines of context that seen (hashLines of the context last sorted) does not cover, in order. The two are
// matched in order: each line of context is matched to the first line of seen after the one matched last that says
// the same, and one with none such is new. So a line said again after what seen ends with is new (a repeated "ok" does
// not hide what came between), as is an edited line, and a line that scrolled off the top of a window and is said
// again at its bottom; lines older than the newest maxLines count as seen. Without seen (never sorted here, or the hub
// restarted) all of context is new.
func since(context string, seen []uint64) string {
	if seen == nil {
		return context
	}
	at := make(map[uint64][]int, len(seen)) // where each line is in seen, ascending
	for i, h := range seen {
		at[h] = append(at[h], i)
	}
	next := 0 // seen's lines before next are matched or passed
	var out []string
	for _, l := range lines(context) {
		where := at[maphash.String(lineSeed, l)]
		if k, _ := slices.BinarySearch(where, next); k < len(where) {
			next = where[k] + 1
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// Named is NamesOwner over names, as a test of a message's text.
func Named(names []string) func(string) bool {
	return func(text string) bool { return NamesOwner(text, names) }
}

// normalize is s as names are matched: NFKC (full- and half-width forms, composed accents), then case folded.
func normalize(s string) string { return cases.Fold().String(norm.NFKC.String(s)) }

// NamesOwner says whether text names the owner: one of names (their name and aliases) as a whole word, after NFKC
// normalization and case folding of both (so full-width Latin, half-width katakana and decomposed accents match). A
// name of fewer than two letters never matches. A neighbouring letter of a script written without spaces (Han, kana,
// Hangul, Thai, Lao, Khmer, Myanmar) is a word boundary, so a name in such a script matches inside a sentence.
func NamesOwner(text string, names []string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	lower := normalize(text)
	for _, n := range names {
		n = normalize(strings.TrimSpace(n))
		if utf8.RuneCountInString(n) < 2 {
			continue
		}
		for from := 0; from < len(lower); {
			i := strings.Index(lower[from:], n)
			if i < 0 {
				break
			}
			start, end := from+i, from+i+len(n)
			before, _ := utf8.DecodeLastRuneInString(lower[:start])
			after, _ := utf8.DecodeRuneInString(lower[end:])
			if !spacedLetter(before, start > 0) && !spacedLetter(after, end < len(lower)) {
				return true
			}
			_, size := utf8.DecodeRuneInString(lower[start:])
			from = start + size
		}
	}
	return false
}

// spacedLetter says a rune next to a match (present: there is one) continues its word: a letter, digit or combining
// mark of a script that separates its words with spaces.
func spacedLetter(r rune, present bool) bool {
	return present && (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r)) &&
		!unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai, unicode.Lao,
			unicode.Khmer, unicode.Myanmar)
}
