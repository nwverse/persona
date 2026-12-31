package extension

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// PeopleLookupNamespace is the RPC namespace for people_lookup contributions.
const PeopleLookupNamespace = "people_lookup"

var peopleLookupPrefix = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// checkPeopleLookup holds a people_lookup item to the point's rules: an id like text_lookup's, an optional display
// name of 1 to 80 characters, and optional distinct source prefixes (up to 8).
func checkPeopleLookup(a PeopleLookupItem) error {
	id := a.ID.String()
	if !textLookupID.MatchString(id) {
		return fmt.Errorf("people_lookup id %q: a-z0-9_- up to 64", id)
	}
	if a.Name != "" && (strings.TrimSpace(a.Name) == "" || utf8.RuneCountInString(a.Name) > 80) {
		return fmt.Errorf("people_lookup %s: a name of 1 to 80 characters", id)
	}
	if a.Prefixes != nil && (len(a.Prefixes) == 0 || len(a.Prefixes) > 8) {
		return fmt.Errorf("people_lookup %s: prefixes, 1 to 8 when given", id)
	}
	seen := map[string]bool{}
	for _, p := range a.Prefixes {
		if !peopleLookupPrefix.MatchString(p) {
			return fmt.Errorf("people_lookup %s: prefix %q: a-z0-9_- up to 32", id, p)
		}
		if seen[p] {
			return fmt.Errorf("people_lookup %s: prefix %q twice", id, p)
		}
		seen[p] = true
	}
	return nil
}
