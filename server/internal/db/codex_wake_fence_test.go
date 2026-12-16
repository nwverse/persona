package db

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/codexwake"
)

// TestCodexWakeFencePersistsAcrossRows proves the wake fence survives a manager restart by
// reading it back through a fresh store call (#33849 gap 2).
func TestCodexWakeFencePersistsAcrossRows(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	expires := time.Now().UTC().Add(10 * time.Minute).Truncate(time.Microsecond)
	row := codexwake.FenceRecord{Machine: "box", Session: "thread-1", Base: "park:2026", Expires: expires, Updated: time.Now().UTC()}
	if err := d.PutCodexWakeFence(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.GetCodexWakeFence(ctx, "box", "thread-1")
	if err != nil || !ok {
		t.Fatalf("get fence ok=%v err=%v", ok, err)
	}
	if got.Base != row.Base || !got.Expires.Equal(expires) {
		t.Fatalf("fence round trip = %+v, want base %q expiry %v", got, row.Base, expires)
	}
	if err := d.DeleteCodexWakeFence(ctx, "box", "thread-1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.GetCodexWakeFence(ctx, "box", "thread-1"); err != nil || ok {
		t.Fatalf("deleted fence ok=%v err=%v", ok, err)
	}
}
