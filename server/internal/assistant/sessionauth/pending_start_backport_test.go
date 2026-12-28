package sessionauth_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
)

func TestBeginCatalogKeepsSpaceCountAndActiveBehavior(t *testing.T) {
	var starts sessionauth.Starts
	catalog := sessionauth.NewStartCatalog("work", "user", true, false)
	end := starts.BeginCatalog("mac", "sess-1", catalog)

	if got := starts.Count("mac"); got != 1 {
		t.Fatalf("Count = %d, want 1", got)
	}
	if !starts.Active("mac") {
		t.Fatal("Active = false while the catalog start is in flight")
	}
	if space, known, ambiguous := starts.Space("mac", "sess-1"); space != "work" || !known || ambiguous {
		t.Fatalf("Space = %q, known=%v ambiguous=%v, want work/true/false", space, known, ambiguous)
	}
	if starts.OutwardPending("mac", "sess-1") {
		t.Fatal("trusted owner start must not be outward")
	}

	end()
	if got := starts.Count("mac"); got != 0 {
		t.Fatalf("Count after release = %d, want 0", got)
	}
	if starts.Active("mac") {
		t.Fatal("Active remained true after release")
	}
	if _, known, _ := starts.Space("mac", "sess-1"); known {
		t.Fatal("Space remained known after release")
	}
	if starts.OutwardPending("mac", "sess-1") {
		t.Fatal("pending start catalog remained after release")
	}
}
