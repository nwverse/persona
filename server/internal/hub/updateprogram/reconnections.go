package updateprogram

// NodeConnection pairs a previously online computer's current connection kind with its live status.
type NodeConnection struct {
	id, kind  string
	connected bool
}

func NewNodeConnection(id, kind string, connected bool) NodeConnection {
	return NodeConnection{id: id, kind: kind, connected: connected}
}

// MissingNodes lists everyone still away and the subset that blocks confirmation at the deadline.
// A connection proves only its own kind works. Keep both lists in the original order for diagnostics.
func MissingNodes(nodes []NodeConnection) (missing, blocked []string) {
	connected := make(map[string]bool)
	for _, n := range nodes {
		if n.connected {
			connected[n.kind] = true
		}
	}
	for _, n := range nodes {
		if !n.connected {
			missing = append(missing, n.id)
			if !connected[n.kind] {
				blocked = append(blocked, n.id)
			}
		}
	}
	return missing, blocked
}
