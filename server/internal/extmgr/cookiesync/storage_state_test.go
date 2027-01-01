package cookiesync

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStorageStateCapabilityAndRules(t *testing.T) {
	if err := CheckStorageStateCapability(true); err != nil {
		t.Fatalf("capable node rejected: %v", err)
	}
	if err := CheckStorageStateCapability(false); !errors.Is(err, ErrStorageStateCapabilityUnsupported) {
		t.Fatalf("incapable node = %v, want ErrStorageStateCapabilityUnsupported", err)
	}
	if MaxStorageStateBody != 8<<20 || MaxStorageStateOrigins != 20 || MaxLocalStorageKeys != 500 || MaxLocalStorageOriginBytes != 1<<20 {
		t.Fatalf("quota constants changed: body=%d origins=%d keys=%d bytes=%d",
			MaxStorageStateBody, MaxStorageStateOrigins, MaxLocalStorageKeys, MaxLocalStorageOriginBytes)
	}
	got, err := ValidateStorageState(proto.BrowserStorageState{
		Sites:   []string{"Example.COM"},
		Cookies: []proto.BrowserCookie{{Name: "sid", Value: "secret-value", Domain: ".www.example.com"}},
		Origins: []browsercookieswire.StorageStateOrigin{{
			Origin:       "https://app.example.com",
			LocalStorage: []browsercookieswire.StorageStateItem{{Name: "token", Value: "secret-value"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sites) != 1 || got.Sites[0] != "example.com" || got.Origins[0].Origin != "https://app.example.com" {
		t.Fatalf("validated = %+v", got)
	}
	if _, err := ValidateStorageState(proto.BrowserStorageState{
		Sites:   []string{"example.com"},
		Origins: []browsercookieswire.StorageStateOrigin{{Origin: "https://example.org"}},
	}); err == nil {
		t.Fatal("mismatched origin site accepted")
	}
	note := SitesNote([]string{"z.example", "a.example", "a.example", "m.example"})
	if note != "a.example,m.example,z.example" {
		t.Fatalf("SitesNote = %q", note)
	}
	many := make([]string, 12)
	for i := range many {
		many[i] = strings.Repeat("s", 1) + string(rune('a'+i)) + ".example"
	}
	if got := SitesNote(many); !strings.HasSuffix(got, " +2") {
		t.Fatalf("SitesNote truncation = %q", got)
	}
}
