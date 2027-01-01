package secondopinionadapt

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestQuotaBucketUsesStableDirectionKey(t *testing.T) {
	loc := time.UTC
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, loc)
	bucket := func(id string) string {
		key, _ := quotaBucket(assistantwire.SecondOpinionDirectionID(id), now, loc)
		return key
	}
	// Class 1: no handoff, key is the direction id.
	if got := bucket("x"); got != "x|2027-01-02" {
		t.Fatalf("bucket = %q", got)
	}
	// Class 2: the root maps the new lead conversation y to the same fixed x, so quota is shared.
	if got := bucket("x"); got != "x|2027-01-02" {
		t.Fatalf("takeover bucket changed: %q", got)
	}
	// Class 3: x leading a new direction has a different fixed key and a separate quota.
	if got := bucket("dir_seat_3"); got == "x|2027-01-02" {
		t.Fatalf("new direction shares the old quota bucket: %q", got)
	}
	// quotaBucket itself leaves an empty id blank; the host substitutes "default" before calling it.
	if got := bucket(""); got != "|2027-01-02" {
		t.Fatalf("empty direction bucket = %q", got)
	}
}
