// Package runtimeowner owns the node's live runtime connections, connection
// identity, cross-connection session ownership, read-only start windows,
// worker attestation, and per-runtime presence/claims state.
//
// All Directory and Conn fields are unexported and guarded under the lock
// hierarchy roModeMu -> b.mu -> h.mu. External packages (including internal/node)
// interact with connections and ownership solely through exported methods and
// value snapshots.
//
//persona:layer application
package runtimeowner
