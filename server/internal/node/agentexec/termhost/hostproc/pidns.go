package hostproc

// PIDNSState is the closed set of how a peer process's PID namespace relates
// to this node's own.
type PIDNSState struct{ kind uint8 }

var (
	pidNSSame    = PIDNSState{kind: 1}
	pidNSForeign = PIDNSState{kind: 2}
	pidNSUnknown = PIDNSState{kind: 3}
)

// IsSame reports whether s represents the node's own PID namespace.
func (s PIDNSState) IsSame() bool { return s == pidNSSame }

// IsForeign reports whether s represents a different inspectable PID namespace.
func (s PIDNSState) IsForeign() bool { return s == pidNSForeign }
