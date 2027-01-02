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

// ContextEntityKind is the closed set of knowledge-base entity kinds carried in ContextBackend envelopes.
// Unrecognized wire values map to ContextEntityKindUnknown via Known.
type ContextEntityKind string

const (
	ContextEntityKindUnknown   ContextEntityKind = ""
	ContextEntityKindChat      ContextEntityKind = "chats"
	ContextEntityKindPerson    ContextEntityKind = "people"
	ContextEntityKindProject   ContextEntityKind = "projects"
	ContextEntityKindDoc       ContextEntityKind = "docs"
	ContextEntityKindMeeting   ContextEntityKind = "meetings"
	ContextEntityKindEvent     ContextEntityKind = "events"
	ContextEntityKindRecording ContextEntityKind = "recordings"
	ContextEntityKindTopic     ContextEntityKind = "topics"
)

// Known returns k when it is a recognized KB entity kind, or ContextEntityKindUnknown otherwise.
func (k ContextEntityKind) Known() ContextEntityKind {
	switch k {
	case ContextEntityKindChat, ContextEntityKindPerson, ContextEntityKindProject,
		ContextEntityKindDoc, ContextEntityKindMeeting, ContextEntityKindEvent,
		ContextEntityKindRecording, ContextEntityKindTopic:
		return k
	default:
		return ContextEntityKindUnknown
	}
}

// Valid reports whether k is a recognized KB entity kind.
func (k ContextEntityKind) Valid() bool { return k.Known() != ContextEntityKindUnknown }

// ContextEntityID identifies a knowledge-base entity in ContextBackend envelopes.
type ContextEntityID string

// ValidForKind reports whether id is a valid identifier for kind.
// Every kind rejects empty, whitespace-only, or control-character IDs, and KindRecording
// enforces the lowercase UUIDv4/UUID format used by recording storage.
func (id ContextEntityID) ValidForKind(kind ContextEntityKind) bool {
	if !kind.Valid() {
		return false
	}
	s := string(id)
	if s == "" || strings.TrimSpace(s) == "" || hasControlChar(s) {
		return false
	}
	if kind == ContextEntityKindRecording {
		return isRecordingUUID(s)
	}
	return true
}

func isRecordingUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// ParseEntityRef validates kind and id together and returns a typed EntityRef.
func ParseEntityRef(kind ContextEntityKind, id ContextEntityID) (EntityRef, error) {
	k := kind.Known()
	if !k.Valid() {
		return EntityRef{}, fmt.Errorf("unknown context entity kind %q", kind)
	}
	if !id.ValidForKind(k) {
		return EntityRef{}, fmt.Errorf("invalid %s entity id %q", k, id)
	}
	return EntityRef{Kind: k, ID: id}, nil
}

// EntityRef identifies a single knowledge-base entity by kind and identifier.
type EntityRef struct {
	Kind ContextEntityKind `json:"kind"`
	ID   ContextEntityID   `json:"id"`
}

// Valid reports whether r names a recognized KB entity kind and a valid ID for that kind.
func (r EntityRef) Valid() bool { return r.ID.ValidForKind(r.Kind) }

// EntityEnvelope carries a committed knowledge-base entity snapshot delivered to ContextBackend.
type EntityEnvelope struct {
	Kind      ContextEntityKind `json:"kind"`
	ID        ContextEntityID   `json:"id"`
	Name      string            `json:"name,omitempty"`
	Summary   string            `json:"summary,omitempty"`
	MetaJSON  []byte            `json:"meta_json,omitempty"`
	UpdatedAt time.Time         `json:"updated_at,omitzero"`
}

// Valid reports whether e carries a valid EntityRef.
func (e EntityEnvelope) Valid() bool { return e.ID.ValidForKind(e.Kind) }

// ContextQuery describes a federated search request dispatched to ContextBackend.SearchContext.
type ContextQuery struct {
	Query string              `json:"query"`
	Kinds []ContextEntityKind `json:"kinds,omitempty"`
	Limit int                 `json:"limit,omitempty"`
	Since time.Time           `json:"since,omitzero"`
	Until time.Time           `json:"until,omitzero"`
}

// Validate checks that every requested kind in q.Kinds is a recognized KB entity kind
// and that Limit is non-negative.
func (q ContextQuery) Validate() error {
	if q.Limit < 0 {
		return fmt.Errorf("context query limit %d must be non-negative", q.Limit)
	}
	for _, k := range q.Kinds {
		if !k.Valid() {
			return fmt.Errorf("unknown context query entity kind %q", k)
		}
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && q.Since.After(q.Until) {
		return fmt.Errorf("context query since %v is after until %v", q.Since, q.Until)
	}
	return nil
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

// Valid reports whether h names a recognized KB entity kind and a valid ID for that kind.
func (h ContextHit) Valid() bool { return h.ID.ValidForKind(h.Kind) }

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

// SPIEndpointConfig configures one local Unix-socket or loopback HTTP runtime SPI sidecar
// in manager.json (file-only; never writable via hub hello, settings API, or client UI).
type SPIEndpointConfig struct {
	Endpoint  string `json:"endpoint"`
	TokenFile string `json:"token_file,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

// SPIConfig is the file-only kb.spi section of manager.json.
// Both blocks are optional and disabled by default when nil or when their Endpoint is empty.
type SPIConfig struct {
	BlobCodec      *SPIEndpointConfig `json:"blob_codec,omitempty"`
	ContextBackend *SPIEndpointConfig `json:"context_backend,omitempty"`
}

// Clone returns a deep copy of c.
func (c SPIConfig) Clone() SPIConfig {
	var out SPIConfig
	if c.BlobCodec != nil {
		cp := *c.BlobCodec
		out.BlobCodec = &cp
	}
	if c.ContextBackend != nil {
		cp := *c.ContextBackend
		out.ContextBackend = &cp
	}
	return out
}

// IsZero reports whether neither SPI endpoint block is configured.
func (c SPIConfig) IsZero() bool {
	return c.BlobCodec == nil && c.ContextBackend == nil
}
