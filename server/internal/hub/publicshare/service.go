package publicshare

// Sharing is the stateful single writer for the conversation/agent share and
// sharing-site takeover surface (SHARE-1, #34788). It owns the in-memory
// sharing-site pointer (sharingSiteState in sharing_site.go) and consumes
// verified gateway permissions, concurrency/ingress gates, and routing facts
// one-way through Host. The root *Hub keeps one lazy Sharing (sharing_host.go)
// and calls it directly; route literals are registered by this package's
// Register... entry points.
type Sharing struct {
	host Host

	// shareSite mirrors the former Hub.shareSite field.
	shareSite sharingSiteState
}

// NewSharing builds the takeover service over a root Host.
func NewSharing(host Host) *Sharing {
	return &Sharing{host: host}
}

// SetHost installs the host after construction. The root constructs the service
// lazily once Hub is fully initialized; tests may also install a fake host.
func (s *Sharing) SetHost(host Host) { s.host = host }

// Host exposes the injected port for adapters and tests.
func (s *Sharing) Host() Host { return s.host }
