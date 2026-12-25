package logread

import "context"

// HistoryPageSource identifies the fixed product entry that reads a stored history page. Its only effect is a
// constant leading SQL comment; no conversation identity, extension identity or request text can enter it.
type HistoryPageSource uint8

const (
	HistoryPageSourceUnknown HistoryPageSource = iota
	HistoryPageSourcePage
	HistoryPageSourceUserInputs
	HistoryPageSourceHandoff
	HistoryPageSourceQuietStored
	HistoryPageSourceConversationRead
	HistoryPageSourceAutofresh
	HistoryPageSourceTailItems
)

type historyPageSourceKey struct{}

// WithHistoryPageSource marks ctx's stored-page reads with one closed source value.
func WithHistoryPageSource(ctx context.Context, source HistoryPageSource) context.Context {
	return context.WithValue(ctx, historyPageSourceKey{}, source)
}

// HistoryPageSQL puts the selected fixed source comment in front of the final statement.
func HistoryPageSQL(ctx context.Context, query string) string {
	source, _ := ctx.Value(historyPageSourceKey{}).(HistoryPageSource)
	return source.comment() + query
}

func (s HistoryPageSource) comment() string {
	switch s {
	case HistoryPageSourcePage:
		return "/* src:hist_page */ "
	case HistoryPageSourceUserInputs:
		return "/* src:hist_user_inputs */ "
	case HistoryPageSourceHandoff:
		return "/* src:hist_handoff */ "
	case HistoryPageSourceQuietStored:
		return "/* src:hist_quiet_stored */ "
	case HistoryPageSourceConversationRead:
		return "/* src:hist_conv_read */ "
	case HistoryPageSourceAutofresh:
		return "/* src:hist_autofresh */ "
	case HistoryPageSourceTailItems:
		return "/* src:hist_tail_items */ "
	default:
		return "/* src:hist_unknown */ "
	}
}
