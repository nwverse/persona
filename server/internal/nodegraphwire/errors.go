package nodegraphwire

import "errors"

// Sentinel errors a graph implementation returns (nodegraph.Kernel and the stores behind it, such as
// internal/nodegraph/pgstore). They live in the stdlib-only contract so stores and callers can share them
// without importing the graph kernel. nodegraph re-exports each under the same name.
var (
	ErrConflict        = errors.New("nodegraph: optimistic concurrency conflict")
	ErrFenced          = errors.New("nodegraph: epoch fenced")
	ErrExpired         = errors.New("nodegraph: lease or grant expired")
	ErrNotFound        = errors.New("nodegraph: entity not found")
	ErrDuplicateSignal = errors.New("nodegraph: duplicate signal idempotency key")
	ErrInvalidClaim    = errors.New("nodegraph: invalid or stale signal claim")
	ErrUnsupported     = errors.New("nodegraph: operation unsupported")
	ErrInvalid         = errors.New("nodegraph: malformed node, connection or signal")
)
