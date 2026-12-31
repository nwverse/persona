package kbwire

import "context"

// Source is where chats come from (Feishu through the Lark extension).
type Source interface {
	Name() string // "lark"
	Chats(ctx context.Context, limit int) ([]SourceChat, error)
	// Messages returns messages newer than after (the latest page when after is ""), oldest first,
	// with the cursor to continue from.
	Messages(ctx context.Context, chat SourceChat, after string, limit int) (msgs []SourceMessage, newer string, more bool, err error)
	// Download saves one media path to dst.
	Download(ctx context.Context, media, dst string) error
}

// ItemSource lists documents, meetings and calendar events (Feishu through the Lark extension).
type ItemSource interface {
	Items(ctx context.Context) ([]Item, error)
	// DocTitle looks up a document's title by its link ("" when it cannot).
	DocTitle(ctx context.Context, url string) string
}

// AccountItemSource is an ItemSource whose title lookup can be bound to one connector account. The platform only
// calls it with an account it independently resolved from the stored item's source references.
type AccountItemSource interface {
	DocTitleForAccount(ctx context.Context, url, account string) string
}

// DocTitle forwards an account-scoped lookup without falling back to an accountless call. An empty account keeps
// the original ItemSource behavior for connectors that do not use accounts.
func DocTitle(ctx context.Context, src ItemSource, url, account string) string {
	if account == "" {
		return src.DocTitle(ctx, url)
	}
	scoped, ok := src.(AccountItemSource)
	if !ok {
		return ""
	}
	return scoped.DocTitleForAccount(ctx, url, account)
}
