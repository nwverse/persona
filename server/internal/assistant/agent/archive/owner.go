package archive

import (
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/nativearchive"
)

// Owner serializes archive mutations per manager. The ledger gate precedes the publication lock. Neither is held
// across a node call or a task check. Its fields are private: packages outside archive can only read published
// snapshots or call the narrow operation methods below.
type Owner struct {
	once   sync.Once
	host   Host
	ledger ledger
	native *nativearchive.Component
}

// Connect binds the manager's live dependencies once, including on a cold read before routes are registered. The
// interface is checked by the compiler, so a missing root method fails the build instead of panicking in a callback.
func (o *Owner) Connect(h Host) *Owner {
	o.once.Do(func() {
		o.host = h
		o.native = nativearchive.New(nativeHost{o}, new(nativearchive.Book))
	})
	return o
}
