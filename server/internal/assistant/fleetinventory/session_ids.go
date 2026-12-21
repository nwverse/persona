package fleetinventory

// SessionIDs returns each item's session id in order, preserving duplicates and empty ids.
func SessionIDs[T any](items []T, id func(T) string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, id(item))
	}
	return out
}
