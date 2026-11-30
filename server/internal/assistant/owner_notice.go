package assistant

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// ownerNoticePrefix marks the second tool-result text block that tells the model a hub-verified owner correction is
// already queued for this conversation (#18709). The prefix is machine-stable so runtimes, tests and future
// mid-turn interjection work can recognize the block; the rest is concise English copy aligned with
// prompts/agents/question_user_spoke.md (close out the turn before more irreversible writes).
const ownerNoticePrefix = "[persona:owner-message-waiting]"

// ownerNoticeBlockMaxBytes bounds the whole appended content block. The bound is on bytes (MCP text and the prompt
// budget are byte/count sensitive), and clipping is rune-safe so a multibyte quote never produces invalid UTF-8.
const ownerNoticeBlockMaxBytes = 500

// ownerNoticeFromMaxRunes caps the sender title before the quote budget is computed.
const ownerNoticeFromMaxRunes = 48

// ownerNoticeFormat is the single rendering template. Its eight arguments are, in order: prefix, count, noun
// ("correction"/"corrections"), verb ("is"/"are"), newest lead (""/"newest "), sender title, age, clipped quote.
// Keeping the template in one constant lets the renderer compute the fixed skeleton length and spend the remaining
// byte budget on the quote, so the 500-byte guarantee holds by construction.
const ownerNoticeFormat = "%s %d verified owner %s %s waiting in this conversation's relay queue (%sfrom %q, %s ago): %q. " +
	"It has not been delivered into your turn yet. Do not start further irreversible external writes; end or yield " +
	"this turn to receive the full message, then follow the newer instruction."

// ownerWaitingNotice is the summarized verified-quote batch rendered into one notice block.
type ownerWaitingNotice struct {
	Count     int
	FromTitle string
	At        time.Time
	QuoteText string
}

// ownerNoticeText is the Service-level entry used by the tool return hook. A zero-value or nil Service (tests and
// any construction path that has not initialized the relay book) answers "" so the tool result stays untouched.
func (s *Service) ownerNoticeText(sessionID string) string {
	if s == nil {
		return ""
	}
	return s.relays.ownerNoticeText(sessionID, time.Now().UTC())
}

// ownerNoticeText returns the notice for the calling conversation's currently-unannounced verified owner quotes.
// It must be called without holding b.mu; the lock is taken inside.
func (b *relayBook) ownerNoticeText(sessionID string, now time.Time) string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ownerNoticeTextLocked(sessionID, now)
}

// ownerNoticeKey identifies one queued message for the per-process announcement dedup set. It mirrors the delivery
// identity used by relay_once.go so the mark survives queue rotation and field updates that do not change identity.
func ownerNoticeKey(sessionID string, msg relayMsg) string {
	return sessionID + "/" + relayMsgID(sessionID, msg)
}

// ownerNoticeTextLocked collects the strictly verified quotes (Quote != nil — only messages the hub verified against
// the owner transcript in relay_quote.go), announces each still-unmarked message exactly once, prunes marks whose
// messages left this session's queue, and renders one bounded block summarizing the newest arrival. The caller holds
// b.mu.
func (b *relayBook) ownerNoticeTextLocked(sessionID string, now time.Time) string {
	quotes := make([]relayMsg, 0)
	current := make(map[string]struct{})
	for _, msg := range b.st.Queue[sessionID] {
		if msg.Quote == nil {
			continue // plain conversation_send / supervision notices are not owner corrections
		}
		quotes = append(quotes, msg)
		current[ownerNoticeKey(sessionID, msg)] = struct{}{}
	}

	if b.ownerNoticeAnnounced == nil {
		b.ownerNoticeAnnounced = make(map[string]struct{})
	}
	// Prune marks for messages that have left this session's queue (dequeued/delivered or dropped). Prefix-scoped
	// to this session; other sessions' marks are untouched.
	prefix := sessionID + "/"
	for key := range b.ownerNoticeAnnounced {
		if strings.HasPrefix(key, prefix) {
			if _, ok := current[key]; !ok {
				delete(b.ownerNoticeAnnounced, key)
			}
		}
	}

	fresh := make([]relayMsg, 0, len(quotes))
	for _, msg := range quotes {
		key := ownerNoticeKey(sessionID, msg)
		if _, announced := b.ownerNoticeAnnounced[key]; !announced {
			fresh = append(fresh, msg)
		}
	}
	if len(fresh) == 0 {
		return "" // nothing new: the tool result must be byte-for-byte the unannotated one
	}
	for _, msg := range fresh {
		b.ownerNoticeAnnounced[ownerNoticeKey(sessionID, msg)] = struct{}{}
	}

	// Summarize the newest arrival by queue order (appends are arrival order; callers seed in arrival order and the
	// queue rank selection only reorders delivery candidates, not the persisted slice order).
	latest := fresh[len(fresh)-1]
	notice := ownerWaitingNotice{
		Count:     len(quotes),
		FromTitle: latest.FromTitle,
		At:        latest.At,
		QuoteText: latest.Quote.Text,
	}
	if strings.TrimSpace(notice.FromTitle) == "" {
		notice.FromTitle = latest.From
	}
	if strings.TrimSpace(notice.FromTitle) == "" {
		notice.FromTitle = "the owner"
	}
	return renderOwnerWaitingNotice(notice, now)
}

// renderOwnerWaitingNotice builds the ≤500-byte block. The quote receives whatever byte budget remains after the
// fixed skeleton (including the capped sender title), and clipping is rune-safe with an ellipsis marker.
func renderOwnerWaitingNotice(n ownerWaitingNotice, now time.Time) string {
	count := n.Count
	if count < 1 {
		count = 1
	}
	noun, verb, newestLead := "correction", "is", ""
	if count != 1 {
		noun, verb, newestLead = "corrections", "are", "newest "
	}
	from := clipOwnerNoticeRunes(strings.TrimSpace(n.FromTitle), ownerNoticeFromMaxRunes)
	age := formatOwnerNoticeAge(now.Sub(n.At))

	// Skeleton with an empty quote fixes every byte except the quote itself.
	skeleton := fmt.Sprintf(ownerNoticeFormat, ownerNoticePrefix, count, noun, verb, newestLead, from, age, "")
	quoteBudget := ownerNoticeBlockMaxBytes - len(skeleton)
	quote := clipOwnerNoticeBytes(strings.TrimSpace(n.QuoteText), quoteBudget)
	return fmt.Sprintf(ownerNoticeFormat, ownerNoticePrefix, count, noun, verb, newestLead, from, age, quote)
}

// clipOwnerNoticeRunes truncates s to at most max runes, adding a single ellipsis when something was removed.
func clipOwnerNoticeRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "…"
}

// clipOwnerNoticeBytes truncates s to at most max bytes while keeping valid UTF-8 and reserving room for an
// ellipsis when clipping happens. When max is too small even for the marker, it returns a rune-safe hard prefix.
func clipOwnerNoticeBytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	marker := "…"
	cut := max - len(marker)
	if cut < 0 {
		var b strings.Builder
		for _, r := range s {
			if b.Len()+utf8.RuneLen(r) > max {
				break
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	var b strings.Builder
	for _, r := range s {
		if b.Len()+utf8.RuneLen(r) > cut {
			break
		}
		b.WriteRune(r)
	}
	b.WriteString(marker)
	return b.String()
}

// formatOwnerNoticeAge renders a compact, honest wait age. Negative or sub-minute durations read "just now".
func formatOwnerNoticeAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}

// appendOwnerWaitingNotice is the tools.go hook: it appends the notice as a separate second text block without
// touching the first block's JSON. When there is no notice it returns result unchanged (same slice header and
// contents), preserving the byte-for-byte no-wait contract.
func appendOwnerWaitingNotice(result proto.ToolResult, sessionID string, s *Service) proto.ToolResult {
	notice := s.ownerNoticeText(sessionID)
	if notice == "" {
		return result
	}
	result.Content = append(result.Content, proto.TextResult(notice, false).Content...)
	return result
}
