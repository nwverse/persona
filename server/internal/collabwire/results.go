package collabwire

// What the manager's collaboration routes answer (internal/extmgr/collab_host.go). They are collabwire's, not
// extwire's: extwire is shared with the hub's program, which links everything extwire imports, and collabwire is not
// a package the hub may link (cmd/persona-hub TestPersonaHubDoesNotLinkTheManager). A new collaboration result goes here
// or in extmgr.

// GroupsResult answers GET /api/v1/collab/groups.
type GroupsResult struct {
	Groups []Group `json:"groups"`
}

// MemberResult answers POST /api/v1/collab/groups/{id}/members.
type MemberResult struct {
	Member GroupMember `json:"member"`
}
