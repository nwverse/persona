package daemonalert

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// SettingKey is the assistant profile setting naming the conversation ids that may receive daemon alerts.
	// It is a JSON array of strings; the empty/unset value denies every target.
	SettingKey = "assistant.daemon_alert_targets"

	SourceDefault = "local-daemon"

	KeyMost    = 128
	TitleMost  = 200
	SourceMost = 64
	StateMost  = 64
	BodyMost   = 4000

	// PairMax and GlobalMax bound accepted alerts in RateWindow: per (source, target), and for the whole manager.
	PairMax    = 3
	GlobalMax  = 10
	RateWindow = 10 * time.Minute

	// Cooldown suppresses the same delivered (target, source, key) until its severity escalates.
	Cooldown = 10 * time.Minute

	// QueueMost is the number of daemon alerts that may wait for one target, across all sources.
	QueueMost = 5
)

var conversationIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

// Alert is a validated local observation. All free-text fields are untrusted data.
type Alert struct {
	ConversationID string
	Key            string
	Title          string
	Severity       string
	Source         string
	Body           string
	State          string
}

// Rejection is a bounded, machine-readable refusal. RetryAfter is seconds for rate_limited.
type Rejection struct {
	Status     assistantwire.DaemonAlertStatus
	Code       string
	Reason     string
	RetryAfter int
}

func (r *Rejection) Error() string { return r.Reason }

func invalid(code, reason string) *Rejection {
	return &Rejection{Status: assistantwire.DaemonAlertInvalid, Code: code, Reason: reason}
}

func failed(code, reason string) *Rejection {
	return &Rejection{Status: assistantwire.DaemonAlertFailed, Code: code, Reason: reason}
}

// CheckRequest validates and normalizes a node request. It never creates or resolves a conversation.
func CheckRequest(in assistantwire.DaemonAlertRequest) (Alert, *Rejection) {
	a := Alert{
		ConversationID: strings.TrimSpace(in.ConversationID.String()),
		Key:            keptwatch.Title(in.Key),
		Title:          keptwatch.Title(in.Title),
		Severity:       strings.TrimSpace(in.Severity),
		Source:         keptwatch.Title(in.Source),
		Body:           keptwatch.Text(in.Body),
		State:          keptwatch.Title(in.State),
	}
	if a.ConversationID == "" {
		return Alert{}, invalid("conversation_id_required", "exactly one non-empty conversation id is required")
	}
	if !conversationIDRe.MatchString(a.ConversationID) {
		return Alert{}, invalid("conversation_id_invalid", "conversation id has invalid characters or is longer than 128 characters")
	}
	if a.Key == "" {
		return Alert{}, invalid("key_required", "--key is required and must be non-empty")
	}
	if utf8.RuneCountInString(a.Key) > KeyMost {
		return Alert{}, invalid("key_too_long", fmt.Sprintf("key exceeds %d characters", KeyMost))
	}
	if a.Title == "" {
		return Alert{}, invalid("title_required", "--title is required and must be non-empty")
	}
	if utf8.RuneCountInString(a.Title) > TitleMost {
		return Alert{}, invalid("title_too_long", fmt.Sprintf("title exceeds %d characters", TitleMost))
	}
	if a.Source == "" {
		a.Source = SourceDefault
	}
	if utf8.RuneCountInString(a.Source) > SourceMost {
		return Alert{}, invalid("source_too_long", fmt.Sprintf("source exceeds %d characters", SourceMost))
	}
	if utf8.RuneCountInString(a.State) > StateMost {
		return Alert{}, invalid("state_too_long", fmt.Sprintf("state exceeds %d characters", StateMost))
	}
	if utf8.RuneCountInString(a.Body) > BodyMost {
		return Alert{}, invalid("body_too_long", fmt.Sprintf("body exceeds %d characters", BodyMost))
	}
	switch a.Severity {
	case "":
		a.Severity = string(assistantwire.DaemonAlertWarning)
	case string(assistantwire.DaemonAlertWarning), string(assistantwire.DaemonAlertCritical):
	default:
		return Alert{}, invalid("severity_invalid", "severity must be warning or critical")
	}
	return a, nil
}

// Target is the manager's read-only view of a possible destination. DirectionSupervisor means the active
// supervision record is a direction lead; it deliberately excludes Space leads and ordinary conversations.
type Target struct {
	ID      string
	Machine string

	// MainID and Allowed are the effective profile settings for this request. They travel with the target facts so
	// Post has one adapter read and cannot accidentally use a different settings snapshot.
	MainID  string
	Allowed []string

	Found               bool
	Assistant           bool
	Pane                bool
	Deleted             bool
	Archived            bool
	Guest               bool
	Background          bool
	Room                bool
	Aside               bool
	Outside             bool
	PlaceholderInactive bool
	Space               bool
	SpaceKnown          bool
	DirectionSupervisor bool
}

// Authorize applies the allowlist and every destination guard. It is fail-closed: missing facts, an unknown Space
// lookup, a missing session or an inactive/non-direction record all reject.
func Authorize(a Alert, mainID string, allowed []string, t Target) *Rejection {
	if a.ConversationID == "main" || (mainID != "" && a.ConversationID == mainID) {
		return failed("main_not_allowed", "the main conversation cannot receive daemon alerts")
	}
	if !Whitelisted(a.ConversationID, allowed) {
		return failed("not_whitelisted", "this conversation is not in assistant.daemon_alert_targets")
	}
	if !t.Found || t.Machine == "" {
		return failed("target_not_found", "active conversation not found")
	}
	if !t.Assistant || t.Pane || t.Deleted || t.Archived {
		return failed("target_not_eligible", "conversation is not an active assistant direction")
	}
	if t.Guest || t.Background || t.Room || t.Aside || t.Outside || t.PlaceholderInactive {
		return failed("target_not_eligible", "conversation kind cannot receive daemon alerts")
	}
	if !t.SpaceKnown || t.Space {
		return failed("target_not_eligible", "Space conversations cannot receive daemon alerts")
	}
	if !t.DirectionSupervisor {
		return failed("target_not_eligible", "target is not an active direction supervisor")
	}
	return nil
}

// Whitelisted reports whether id is exactly listed. There is no wildcard, prefix or "allow all" value.
func Whitelisted(id string, allowed []string) bool {
	for _, entry := range allowed {
		if strings.TrimSpace(entry) == id {
			return true
		}
	}
	return false
}

// NormalizeTargets trims, de-duplicates and sorts no entries: profile order is preserved. Empty values are dropped.
func NormalizeTargets(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, raw := range in {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// ParseTargetsValue accepts a JSON string array (the profile shape), a JSON string, or comma/newline separated ids
// from the settings tool. It rejects invalid ids instead of silently keeping a typo that would deny or misroute alerts.
func ParseTargetsValue(raw json.RawMessage) ([]string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == `""` || trimmed == "[]" {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return checkedTargets(list)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil, fmt.Errorf("value must be a JSON array of conversation ids or a comma-separated string")
	}
	parts := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' || r == ' ' || r == '\t' })
	return checkedTargets(parts)
}

func checkedTargets(in []string) ([]string, error) {
	out := NormalizeTargets(in)
	for _, id := range out {
		if !conversationIDRe.MatchString(id) {
			return nil, fmt.Errorf("invalid conversation id %q", id)
		}
	}
	return out, nil
}

// FormatTargets is the settings tool's readable value.
func FormatTargets(in []string) string { return strings.Join(NormalizeTargets(in), ", ") }
