package desktop

import (
	"context"
	"errors"
)

var openLinkOverride func(context.Context, string) error

// OpenLink opens a Claude Desktop session link using the platform handler, or
// the active test override when installed.
func OpenLink(ctx context.Context, link string) error {
	if openLinkOverride != nil {
		return openLinkOverride(ctx, link)
	}
	return openPlatformSessionLink(ctx, link)
}

// OverrideOpenLinkForTest replaces the desktop link opener for tests and
// returns a restore function.
func OverrideOpenLinkForTest(fn func(context.Context, string) error) func() {
	old := openLinkOverride
	openLinkOverride = fn
	return func() { openLinkOverride = old }
}

// openSessionLink validates a claude:// desktop link and hands it to the shell
// opener only when the platform reports the protocol registered. The
// registration probe and opener are injected so the rule stays platform-free.
// The context is checked first so a cancelled send never touches the registry
// or shell.
func openSessionLink(ctx context.Context, link string, registered func() bool, open func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validSessionLink(link) {
		return errors.New("invalid Claude desktop session link")
	}
	if !registered() {
		return errors.New("claude:// is not registered")
	}
	return open(link)
}
