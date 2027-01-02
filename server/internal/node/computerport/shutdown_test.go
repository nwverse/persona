package computerport

import "testing"

func TestBrowserShutdownHook(t *testing.T) {
	old := browserShutdown
	defer func() { browserShutdown = old }()

	browserShutdown = nil
	ShutdownBrowser() // no-op without a linked browser module

	calls := 0
	ProvideBrowserShutdown(func() { calls++ })
	ShutdownBrowser()
	ShutdownBrowser()
	if calls != 2 {
		t.Fatalf("shutdown hook calls = %d, want 2", calls)
	}
}
