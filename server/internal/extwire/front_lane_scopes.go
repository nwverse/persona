package extwire

// Asking who should take a request is part of asking Persona: it reads and sends nothing (#52083).
func init() {
	addRouteScopes(map[string]string{"POST /api/v1/assistant/conversations/{id}/front-lane": ScopeAssistantAsk})
}
