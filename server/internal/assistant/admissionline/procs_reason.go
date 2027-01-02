package admissionline

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// ProcsKey is the stable machine-readable exclusion and queue key for the concurrency cap line.
	ProcsKey = "assistant-tasks.admission_procs"

	// ProcsSourceSessions marks an admission_procs hit backed by the fleet's working-session snapshot.
	ProcsSourceSessions = "working_sessions"
	// ProcsSourceFallback marks an admission_procs hit that fell back to the node's OS process count.
	ProcsSourceFallback = "claude_procs"

	// ProcsArgSource records whether admission_procs counted working_sessions or fell back to claude_procs.
	ProcsArgSource = "source"
	// ProcsArgSessions lists bounded owner-visible display labels of non-private, non-main working sessions.
	ProcsArgSessions = "sessions"
	// ProcsArgSessionIDs lists bounded non-private, non-main working session IDs for structured hub logs.
	ProcsArgSessionIDs = "session_ids"
	// ProcsArgPrivateSessions counts working sessions in private or unknown-space contexts without titles or IDs.
	ProcsArgPrivateSessions = "private_sessions"
	// ProcsArgMoreSessions records how many additional non-private working sessions were omitted past the cap.
	ProcsArgMoreSessions = "more_sessions"
	// ProcsArgReserved records in-flight admitted starts not yet visible in the session snapshot.
	ProcsArgReserved = "reserved"
	// ProcsArgIncludesMain reports whether the main conversation is among the occupying working sessions.
	ProcsArgIncludesMain = "includes_main"
	// ProcsArgMainSession records the occupying main conversation's session ID for owner diagnostics/logs.
	ProcsArgMainSession = "main_session"

	// MaxProcsOccupantItems bounds how many occupying sessions appear in owner refusal text and logs.
	MaxProcsOccupantItems = 5
	// MaxProcsOccupantRunes bounds each listed session or task label so prompts and logs stay compact.
	MaxProcsOccupantRunes = 48
)

type scopedCallerKey struct{}

// WithScopedCaller marks ctx as originating from an extension or scoped token whose admission errors must
// preserve the BuildScopedRecommendations privacy boundary, when scoped.
func WithScopedCaller(ctx context.Context, scoped bool) context.Context {
	return context.WithValue(ctx, scopedCallerKey{}, scoped)
}

// IsScopedCaller reports whether ctx carries the scoped/extension privacy redaction mark.
func IsScopedCaller(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(scopedCallerKey{}).(bool)
	return v
}

// ScopedReason is reason when the scoped caller of ctx gave it, and so may read it back, else "".
func ScopedReason(ctx context.Context, reason string) string {
	if !IsScopedCaller(ctx) {
		return ""
	}
	return reason
}

// ProcsOccupant describes one working session occupying a concurrency slot for owner-side diagnostics.
// Fields stay unexported to respect the library layer's record rules.
type ProcsOccupant struct {
	sessionID    string
	label        string
	isMain       bool
	privateSpace bool
}

// NewProcsOccupant constructs a non-private ProcsOccupant from a session ID, optional display label, and main-chat flag.
func NewProcsOccupant(sessionID, label string, isMain bool) ProcsOccupant {
	return ProcsOccupant{sessionID: sessionID, label: label, isMain: isMain}
}

// NewPrivateSpaceProcsOccupant constructs an opaque private-space occupant carrying neither title nor session ID.
func NewPrivateSpaceProcsOccupant() ProcsOccupant {
	return ProcsOccupant{privateSpace: true}
}

// AttachProcsOccupants records bounded, JSON-serializable owner attribution on an admission_procs args map.
// Private-space occupants contribute only an aggregate integer count (never titles or IDs).
// It is a no-op when args is nil or does not represent a working-sessions snapshot refusal.
func AttachProcsOccupants(args i18n.Args, occupants []ProcsOccupant, claims int) {
	if args == nil || PlacementArg(args, ProcsArgSource, "") != ProcsSourceSessions {
		return
	}
	var includesMain bool
	var mainSession string
	var privateCount int
	var others []string
	var otherIDs []string
	for _, occ := range occupants {
		if occ.privateSpace {
			privateCount++
			continue
		}
		if occ.isMain && !includesMain {
			includesMain = true
			if strings.TrimSpace(occ.sessionID) != "" {
				mainSession = clipProcsLabel(occ.sessionID, MaxProcsOccupantRunes)
			}
			continue
		}
		id := clipProcsLabel(occ.sessionID, MaxProcsOccupantRunes)
		label := clipProcsLabel(occ.label, MaxProcsOccupantRunes)
		if label == "" {
			label = id
		}
		if label != "" {
			others = append(others, label)
		}
		if id != "" {
			otherIDs = append(otherIDs, id)
		}
	}
	if includesMain {
		args[ProcsArgIncludesMain] = true
		if mainSession != "" {
			args[ProcsArgMainSession] = mainSession
		}
	}
	if privateCount > 0 {
		args[ProcsArgPrivateSessions] = privateCount
	}
	maxOthers := MaxProcsOccupantItems
	if includesMain && maxOthers > 0 {
		maxOthers--
	}
	if privateCount > 0 && maxOthers > 0 {
		maxOthers--
	}
	if len(others) > maxOthers {
		args[ProcsArgMoreSessions] = len(others) - maxOthers
		others = others[:maxOthers]
	}
	if len(otherIDs) > maxOthers {
		otherIDs = otherIDs[:maxOthers]
	}
	if len(others) > 0 {
		args[ProcsArgSessions] = others
	}
	if len(otherIDs) > 0 {
		args[ProcsArgSessionIDs] = otherIDs
	}
	if claims > 0 {
		args[ProcsArgReserved] = claims
	}
}

// SanitizeLogArgs returns a log-safe copy of args for structured hub logs. For admission_procs it retains
// only counts, counting source, main-chat flags, private-session aggregate count, and bounded non-private
// session IDs—never session or task titles.
func SanitizeLogArgs(key string, args i18n.Args) i18n.Args {
	if key != ProcsKey || len(args) == 0 {
		return args
	}
	out := make(i18n.Args, len(args))
	for _, k := range []string{
		"count",
		"limit",
		ProcsArgSource,
		ProcsArgIncludesMain,
		ProcsArgMainSession,
		ProcsArgSessionIDs,
		ProcsArgPrivateSessions,
		ProcsArgMoreSessions,
		ProcsArgReserved,
	} {
		if v, ok := args[k]; ok {
			out[k] = v
		}
	}
	return out
}

// FormatProcsText renders an owner-visible admission_procs message in lang, distinguishing working-session
// snapshots from process-count fallbacks, listing bounded non-private occupants plus an opaque aggregate
// label for private spaces, and noting main-chat limit=1 behavior.
func FormatProcsText(lang i18n.Lang, args i18n.Args) string {
	return formatProcsText(lang, args, false)
}

func formatProcsText(lang i18n.Lang, args i18n.Args, idsOnly bool) string {
	if PlacementArg(args, ProcsArgSource, "") == ProcsSourceFallback {
		return i18n.T(lang, "assistant-tasks.admission_procs_fallback", args)
	}
	count, hasCount := procsArgInt(args, "count")
	limit, hasLimit := procsArgInt(args, "limit")
	baseKey := ProcsKey
	if hasCount && count == 1 {
		baseKey = "assistant-tasks.admission_procs_one"
	}
	text := i18n.T(lang, baseKey, args)

	includesMain := procsArgBool(args, ProcsArgIncludesMain)
	var sessions []string
	if idsOnly {
		sessions = procsArgStrings(args, ProcsArgSessionIDs)
	} else {
		sessions = procsArgStrings(args, ProcsArgSessions)
	}
	privateCount, _ := procsArgInt(args, ProcsArgPrivateSessions)
	more, _ := procsArgInt(args, ProcsArgMoreSessions)
	reserved, _ := procsArgInt(args, ProcsArgReserved)

	var items []string
	if includesMain {
		items = append(items, i18n.T(lang, "assistant-tasks.admission_procs_main_chat"))
	}
	items = append(items, sessions...)
	if privateCount > 0 {
		privKey := "assistant-tasks.admission_procs_private_space"
		if privateCount == 1 {
			privKey = "assistant-tasks.admission_procs_private_space_one"
		}
		items = append(items, i18n.T(lang, privKey, i18n.Args{"count": privateCount}))
	}
	if more > 0 {
		items = append(items, i18n.T(lang, "assistant-tasks.admission_procs_more", i18n.Args{"count": more}))
	}
	if reserved > 0 {
		resKey := "assistant-tasks.admission_procs_reserved"
		if reserved == 1 {
			resKey = "assistant-tasks.admission_procs_reserved_one"
		}
		items = append(items, i18n.T(lang, resKey, i18n.Args{"count": reserved}))
	}
	if len(items) > 0 {
		sep := i18n.T(lang, "assistant-tasks.placement_part_sep")
		text += i18n.T(lang, "assistant-tasks.admission_procs_active_list", i18n.Args{
			"items": strings.Join(items, sep),
		})
	}
	if hasLimit && limit == 1 && includesMain {
		text += i18n.T(lang, "assistant-tasks.admission_procs_limit_one_main_note")
	}
	return text
}

// FormatScopedProcsText renders an admission_procs message for extension and scoped callers. It strictly
// redacts global counts, occupying session titles/IDs, private-space counts, main-chat status, and
// in-flight reservation counts, preserving only the configured limit (when present) and counting basis.
func FormatScopedProcsText(lang i18n.Lang, args i18n.Args) (string, i18n.Args) {
	fallback := PlacementArg(args, ProcsArgSource, "") == ProcsSourceFallback
	limit := PlacementArg(args, "limit", "")
	if limit != "" {
		scopedArgs := i18n.Args{"limit": limit}
		key := "assistant-tasks.admission_procs_scoped"
		if fallback {
			key = "assistant-tasks.admission_procs_fallback_scoped"
		}
		return i18n.T(lang, key, scopedArgs), scopedArgs
	}
	key := "assistant-tasks.admission_procs_scoped_no_limit"
	if fallback {
		key = "assistant-tasks.admission_procs_fallback_scoped_no_limit"
	}
	return i18n.T(lang, key), nil
}

// FormatReasonText renders an admission refusal message for either owner or scoped callers.
func FormatReasonText(lang i18n.Lang, reason *i18n.Message, scoped bool) string {
	if reason == nil {
		return ""
	}
	if reason.Key == ProcsKey {
		if scoped {
			text, _ := FormatScopedProcsText(lang, reason.Args)
			return text
		}
		return FormatProcsText(lang, reason.Args)
	}
	return reason.Text(lang)
}

// FormatLogReasonText renders an admission refusal message safe for hub logs (never including session titles).
func FormatLogReasonText(lang i18n.Lang, reason *i18n.Message) string {
	if reason == nil {
		return ""
	}
	if reason.Key == ProcsKey {
		return formatProcsText(lang, SanitizeLogArgs(reason.Key, reason.Args), true)
	}
	return reason.Text(lang)
}

// HasChangedWorkingCapToOne reports whether after introduces or changes a working-session cap of 1 that
// applies to the main-chat/hub computer. In StaticLimits/EffectiveLimits, global MaxClaudeProcs does not
// apply to the hub computer and remote per-machine overrides do not run the main chat, so only hub-level,
// hub-machine, and applicable global-window overrides trigger the main-chat reply warning.
func HasChangedWorkingCapToOne(before, after assistantwire.AdmissionSettings, hubMachine string) bool {
	hubHasNonOneStatic := false
	if hubMachine != "" {
		prevHub := before.Machines[hubMachine]
		afterHub := after.Machines[hubMachine]
		if isCapOne(afterHub.MaxClaudeProcs) && !sameIntPtr(prevHub.MaxClaudeProcs, afterHub.MaxClaudeProcs) {
			return true
		}
		if windowCapChangedToOne(prevHub.Windows, afterHub.Windows) {
			return true
		}
		if afterHub.MaxClaudeProcs != nil && *afterHub.MaxClaudeProcs > 1 {
			hubHasNonOneStatic = true
		}
	}
	if hubHasNonOneStatic {
		return false
	}
	if isCapOne(after.HubMaxClaudeProcs) && !sameIntPtr(before.HubMaxClaudeProcs, after.HubMaxClaudeProcs) {
		return true
	}
	if windowCapChangedToOne(before.Windows, after.Windows) {
		return true
	}
	return false
}

func isCapOne(v *int) bool { return v != nil && *v == 1 }

func sameIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func windowCapChangedToOne(before, after []assistantwire.AdmissionWindow) bool {
	for i := range after {
		if !isCapOne(after[i].MaxClaudeProcs) {
			continue
		}
		key := windowKey(&after[i], i)
		prev, ok := findWindow(before, key)
		if !ok || !sameIntPtr(prev.MaxClaudeProcs, after[i].MaxClaudeProcs) {
			return true
		}
	}
	return false
}

func clipProcsLabel(raw string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(raw))
	space := false
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
				space = true
			}
			continue
		}
		b.WriteRune(r)
		space = false
	}
	s := strings.TrimSpace(b.String())
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes == 1 {
		return "…"
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func procsArgInt(args i18n.Args, key string) (int, bool) {
	if args == nil {
		return 0, false
	}
	v, ok := args[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(n))
		return i, err == nil
	default:
		i, err := strconv.Atoi(strings.TrimSpace(fmt.Sprint(v)))
		return i, err == nil
	}
}

func procsArgBool(args i18n.Args, key string) bool {
	if args == nil {
		return false
	}
	b, ok := args[key].(bool)
	return ok && b
}

func procsArgStrings(args i18n.Args, key string) []string {
	if args == nil {
		return nil
	}
	switch v := args[key].(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}
