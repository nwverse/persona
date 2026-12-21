package entrysources

// WorkerKnowledgeAllowed is the shared fail-closed gate for worker_recall.
// Callers resolve the task and privacy facts in their owning component, while
// this pure decision keeps discovery and direct calls on one rule.
func WorkerKnowledgeAllowed(machine, session string, knowledgeOn, destination bool, callerSpace string, linked, privacyBlocked, guestOK bool) bool {
	return machine != "" && session != "" && knowledgeOn && destination && callerSpace == "" && linked && !privacyBlocked && guestOK
}
