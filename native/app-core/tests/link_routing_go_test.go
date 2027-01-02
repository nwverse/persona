// Go test overlay for the optional offline differential. The shared fixture helper
// calls Validate with a deterministic resolver, never the machine's DNS settings.
package netaddr

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeLinkClassification(t *testing.T) {
	dir := os.Getenv("PERSONA_LINK_TEST_DIR")
	if !filepath.IsAbs(dir) {
		t.Fatal("expected a temporary directory for the offline classification batch")
	}
	data, err := os.ReadFile(filepath.Join(dir, "urls.json"))
	if err != nil {
		t.Fatal(err)
	}
	var urls []string
	if err := json.Unmarshal(data, &urls); err != nil {
		t.Fatal(err)
	}
	classes := make([]string, len(urls))
	for i, raw := range urls {
		class, allowed := fixtureClassification(raw, true)
		without, denied := fixtureClassification(raw, false)
		if class != without {
			t.Fatalf("row %d: consent changed the classification", i)
		}
		var wantAllowed, wantDenied error
		switch class {
		case ClassPublic:
		case ClassPrivate:
			wantDenied = ErrPrivateBlocked
		case ClassMetadata:
			wantAllowed, wantDenied = ErrMetadataBlocked, ErrMetadataBlocked
		case "invalid":
			wantAllowed, wantDenied = ErrInvalidURL, ErrInvalidURL
		default:
			t.Fatalf("row %d: unexpected class %q", i, class)
		}
		if !errors.Is(allowed, wantAllowed) || !errors.Is(denied, wantDenied) {
			t.Fatalf("row %d: inconsistent consent results for %s: %v, %v", i, class, allowed, denied)
		}
		classes[i] = class
	}
	data, err = json.Marshal(classes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "classes.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
