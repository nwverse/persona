package sessionexec

// WorkspaceLaunch is the prepared workspace used by a driver at its first side effect.
type WorkspaceLaunch interface {
	Root() string
	BeforeDispatch(string) error
}

// BeforeWorkspaceDispatch preserves an existing intent on resume. A normal start
// has no workspace. Check the concrete pointer before binding the capability.
func BeforeWorkspaceDispatch[T any, P interface {
	*T
	WorkspaceLaunch
}](launch P, expectedID string) error {
	if launch == nil {
		return nil
	}
	return launch.BeforeDispatch(expectedID)
}
