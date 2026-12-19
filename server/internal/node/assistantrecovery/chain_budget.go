package assistantrecovery

// SpendRetry marks key's same-model continuation as spent. The node chain owns
// the availability predicate (one retry per model key); this single helper is
// the shared write for the ordinary retry and the safeguards/route branches so
// the budget transition has one implementation.
func SpendRetry(retried map[string]bool, key string) { retried[key] = true }

// ToolSearchRetry is the chain's single tool-search-forced same-model resend.
// It reports whether this call spends the one retry.
func ToolSearchRetry(spent *bool) bool {
	if *spent {
		return false
	}
	*spent = true
	return true
}
