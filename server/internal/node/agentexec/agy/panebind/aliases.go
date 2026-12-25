package panebind

import "slices"

// ConversationAliases retains the native conversation name and recent panes
// whose names are not claimed by a current row.
func ConversationAliases(have []string, native string, earlier []string, listed map[string]int, limit int) []string {
	var names []string
	if _, present := listed[native]; !present {
		names = append(names, native)
	}
	for _, id := range earlier {
		if _, present := listed[id]; !present && len(names) < limit {
			names = append(names, id)
		}
	}
	all := slices.Clip(have)
	for _, id := range names {
		if !slices.Contains(have, id) {
			all = append(all, id)
		}
	}
	return all
}
