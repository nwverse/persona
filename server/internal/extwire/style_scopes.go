package extwire

// ScopeStyleRead lets an extension read tone cards (docs/extensions/extensions.md "Tone cards (style.*)"): the card that
// speaks at a place (style.resolve, also GET /api/v1/style/resolve) and the cards and bindings of a revision
// (style.current). Read only; granted by name only.
const ScopeStyleRead = "style.read"

// ScopeStyleWrite lets an extension propose a change to tone cards and their bindings (style.propose) and follow its
// proposal (style.proposal). Nothing changes until the owner allows it on the phone; granted by name only.
const ScopeStyleWrite = "style.write"

func init() {
	addRouteScopes(map[string]string{"GET /api/v1/style/resolve": ScopeStyleRead})
}
