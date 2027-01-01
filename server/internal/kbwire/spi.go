package kbwire

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// KeyScope is an opaque, domain-neutral encryption scope tag passed to BlobCodec.
// ScopePersonal ("personal") is the default scope for owner-private knowledge-base files.
// Shared scopes take the canonical form "shared:<group_id>" constructed via SharedKeyScope.
type KeyScope string

const (
	// ScopePersonal is the default KeyScope for personal, non-shared knowledge-base data.
	ScopePersonal KeyScope = "personal"

	sharedKeyScopePrefix = "shared:"
)

// SharedKeyScope constructs a KeyScope for a shared/group space ("shared:<groupID>").
// It rejects empty identifiers and any ASCII control characters (including NUL, CR, LF, and DEL).
func SharedKeyScope(groupID string) (KeyScope, error) {
	if groupID == "" {
		return "", fmt.Errorf("shared key scope group id is empty")
	}
	if hasControlChar(groupID) || strings.TrimSpace(groupID) == "" {
		return "", fmt.Errorf("shared key scope group id %q contains invalid characters", groupID)
	}
	return KeyScope(sharedKeyScopePrefix + groupID), nil
}

// Valid reports whether s is a valid, non-empty KeyScope without control characters.
func (s KeyScope) Valid() bool {
	if s == "" {
		return false
	}
	str := string(s)
	if hasControlChar(str) || strings.TrimSpace(str) == "" {
		return false
	}
	if s == ScopePersonal {
		return true
	}
	if rest, ok := strings.CutPrefix(str, sharedKeyScopePrefix); ok {
		return rest != "" && strings.TrimSpace(rest) != ""
	}
	return true
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// BlobCodec is an optional, domain-neutral storage-layer envelope codec seam.
// Implementations may encrypt/authenticate persisted bytes with associated data (AAD)
// scoped by KeyScope. The default IdentityBlobCodec passes bytes through unchanged.
type BlobCodec interface {
	Seal(ctx context.Context, scope KeyScope, aad []byte, plaintext []byte) ([]byte, error)
	Open(ctx context.Context, scope KeyScope, aad []byte, ciphertext []byte) ([]byte, error)
}

// IdentityBlobCodec is the zero-overhead default BlobCodec that returns bytes unchanged.
type IdentityBlobCodec struct{}

// Seal returns plaintext unchanged after validating the scope.
func (IdentityBlobCodec) Seal(_ context.Context, scope KeyScope, _ []byte, plaintext []byte) ([]byte, error) {
	if !scope.Valid() {
		return nil, fmt.Errorf("invalid key scope %q", scope)
	}
	return plaintext, nil
}

// Open returns ciphertext unchanged after validating the scope.
func (IdentityBlobCodec) Open(_ context.Context, scope KeyScope, _ []byte, ciphertext []byte) ([]byte, error) {
	if !scope.Valid() {
		return nil, fmt.Errorf("invalid key scope %q", scope)
	}
	return ciphertext, nil
}

// ContextEntityKind identifies a knowledge-base entity's kind in ContextBackend envelopes.
type ContextEntityKind string

// ContextEntityID identifies a knowledge-base entity in ContextBackend envelopes.
type ContextEntityID string

// EntityRef identifies a single knowledge-base entity by kind and identifier.
type EntityRef struct {
	Kind ContextEntityKind `json:"kind"`
	ID   ContextEntityID   `json:"id"`
}

// EntityEnvelope carries a committed knowledge-base entity snapshot delivered to ContextBackend.
type EntityEnvelope struct {
	Kind      ContextEntityKind `json:"kind"`
	ID        ContextEntityID   `json:"id"`
	Name      string            `json:"name,omitempty"`
	Summary   string            `json:"summary,omitempty"`
	MetaJSON  []byte            `json:"meta_json,omitempty"`
	UpdatedAt time.Time         `json:"updated_at,omitzero"`
}

// ContextQuery describes a federated search request dispatched to ContextBackend.SearchContext.
type ContextQuery struct {
	Query string              `json:"query"`
	Kinds []ContextEntityKind `json:"kinds,omitempty"`
	Limit int                 `json:"limit,omitempty"`
	Since time.Time           `json:"since,omitzero"`
	Until time.Time           `json:"until,omitzero"`
}

// ContextHit is a single ranked match returned by ContextBackend.SearchContext.
type ContextHit struct {
	Kind    ContextEntityKind `json:"kind"`
	ID      ContextEntityID   `json:"id"`
	Title   string            `json:"title,omitempty"`
	Snippet string            `json:"snippet,omitempty"`
	Score   float64           `json:"score,omitempty"`
	Source  string            `json:"source,omitempty"`
}

// ContextBackend is an optional, domain-neutral post-commit context hook and external search seam.
// PutEntity and DeleteEntity are invoked strictly after local file commits and after all Store
// locks are released. The default NoopContextBackend performs no work and returns nil.
type ContextBackend interface {
	PutEntity(ctx context.Context, env EntityEnvelope) error
	DeleteEntity(ctx context.Context, ref EntityRef) error
	SearchContext(ctx context.Context, q ContextQuery) ([]ContextHit, error)
}

// NoopContextBackend is the default no-op ContextBackend implementation.
type NoopContextBackend struct{}

// PutEntity is a no-op that returns nil.
func (NoopContextBackend) PutEntity(context.Context, EntityEnvelope) error { return nil }

// DeleteEntity is a no-op that returns nil.
func (NoopContextBackend) DeleteEntity(context.Context, EntityRef) error { return nil }

// SearchContext is a no-op that returns nil, nil.
func (NoopContextBackend) SearchContext(context.Context, ContextQuery) ([]ContextHit, error) {
	return nil, nil
}
