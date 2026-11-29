// Package peerwire defines the RPC contracts exchanged by paired hubs.
//
//persona:layer contract
package peerwire

import (
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Peer-link RPC method names.
const (
	MethodHello  = "hello"
	MethodUnpair = "unpair"
)

var (
	HelloMethod  = buswire.Method[Hello, Hello]{Name: MethodHello}
	UnpairMethod = buswire.Method[buswire.None, buswire.None]{Name: MethodUnpair}
)

// Hello identifies a hub and carries its version and mesh epoch on link setup.
type Hello struct {
	HubID   wireids.HubID `json:"hub_id"`
	Name    string        `json:"name"`
	Version string        `json:"version,omitempty"`
	Epoch   int64         `json:"epoch"`
}
