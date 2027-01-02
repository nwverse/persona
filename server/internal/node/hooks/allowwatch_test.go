package hooks

import (
	"testing"
)

func TestOlderAllowCannotClearNewDialog(t *testing.T) {
	var w Dialogs
	old := w.BeginDialog("s", "old")
	current := w.BeginDialog("s", "new")
	w.ObserveDialog("s", current, "Still waiting", false)
	if _, _, ok := w.ObserveDialog("s", old, "", true); ok {
		t.Fatal("stale observation claimed the new dialog")
	}
	w.ForgetAllowDialog("old")
	if got := w.AllowDialog("s"); got != "Still waiting" {
		t.Fatalf("new dialog lost: %q", got)
	}
	w.ForgetAllowDialog("new")
	if w.AllowDialog("s") != "" || !w.WatchingDialog("s") {
		t.Fatal("typing must clear the heading and keep the watch")
	}
}
