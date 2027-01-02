package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// Domain-neutral storage envelope codec and post-commit context hook contracts,
// aliased from the kbwire contract package so callers importing internal/kb use
// the same types without adding exported records or named primitives to internal/kb.
type (
	KeyScope          = kbwire.KeyScope
	BlobCodec         = kbwire.BlobCodec
	IdentityBlobCodec = kbwire.IdentityBlobCodec

	ContextEntityKind  = kbwire.ContextEntityKind
	ContextEntityID    = kbwire.ContextEntityID
	EntityRef          = kbwire.EntityRef
	EntityEnvelope     = kbwire.EntityEnvelope
	ContextQuery       = kbwire.ContextQuery
	ContextHit         = kbwire.ContextHit
	ContextBackend     = kbwire.ContextBackend
	NoopContextBackend = kbwire.NoopContextBackend
)

// ScopePersonal is the default KeyScope for personal knowledge-base files.
const (
	ScopePersonal              = kbwire.ScopePersonal
	ContextEntityKindUnknown   = kbwire.ContextEntityKindUnknown
	ContextEntityKindChat      = kbwire.ContextEntityKindChat
	ContextEntityKindPerson    = kbwire.ContextEntityKindPerson
	ContextEntityKindProject   = kbwire.ContextEntityKindProject
	ContextEntityKindDoc       = kbwire.ContextEntityKindDoc
	ContextEntityKindMeeting   = kbwire.ContextEntityKindMeeting
	ContextEntityKindEvent     = kbwire.ContextEntityKindEvent
	ContextEntityKindRecording = kbwire.ContextEntityKindRecording
	ContextEntityKindTopic     = kbwire.ContextEntityKindTopic
)

// SharedKeyScope constructs a validated "shared:<groupID>" KeyScope.
func SharedKeyScope(groupID string) (KeyScope, error) {
	return kbwire.SharedKeyScope(groupID)
}

// ParseEntityRef validates a ContextEntityKind and ContextEntityID pair.
func ParseEntityRef(kind ContextEntityKind, id ContextEntityID) (EntityRef, error) {
	return kbwire.ParseEntityRef(kind, id)
}

// SetBlobCodec installs an optional storage-layer envelope codec on s.
// When codec is nil (the default), persisted files follow the unchanged plaintext fast path.
// When scopeResolver is nil, files default to ScopePersonal.
// Call before serving concurrent reads/writes or under external synchronization; the hook
// reference itself is protected by spiMu.
func (s *Store) SetBlobCodec(codec BlobCodec, scopeResolver func(kind, id, relPath string) KeyScope) {
	if s == nil {
		return
	}
	s.spiMu.Lock()
	s.blobCodec = codec
	s.blobScope = scopeResolver
	s.spiMu.Unlock()
}

// SetContextBackend installs an optional post-commit context hook and federated search backend on s.
// Passing nil restores the default no-op behavior. Callbacks are always invoked strictly after local
// file commits and after all Store locks have been released.
func (s *Store) SetContextBackend(b ContextBackend) {
	if s == nil {
		return
	}
	s.spiMu.Lock()
	s.contextBackend = b
	s.spiMu.Unlock()
}

// SetContextBackendErrorHandler installs an optional observer for non-fatal errors returned by
// ContextBackend.PutEntity or ContextBackend.DeleteEntity post-commit callbacks.
// Local files remain committed regardless of callback errors.
func (s *Store) SetContextBackendErrorHandler(fn func(op string, ref EntityRef, err error)) {
	if s == nil {
		return
	}
	s.spiMu.Lock()
	s.contextBackendErr = fn
	s.spiMu.Unlock()
}

func (s *Store) blobCodecConfig() (BlobCodec, func(kind, id, relPath string) KeyScope) {
	if s == nil {
		return nil, nil
	}
	s.spiMu.RLock()
	codec := s.blobCodec
	resolver := s.blobScope
	s.spiMu.RUnlock()
	return codec, resolver
}

func (s *Store) contextBackendConfig() (ContextBackend, func(op string, ref EntityRef, err error)) {
	if s == nil {
		return nil, nil
	}
	s.spiMu.RLock()
	backend := s.contextBackend
	errHandler := s.contextBackendErr
	s.spiMu.RUnlock()
	return backend, errHandler
}

// blobAAD constructs the deterministic Associated Authenticated Data binding a persisted blob
// to its entity kind, safe entity ID, and file name.
func blobAAD(kind, id, file string) []byte {
	return []byte("kb/v1/" + kind + "/" + SafeID(id) + "/" + file)
}

func resolveBlobScope(resolver func(kind, id, relPath string) KeyScope, kind, id, file string) (KeyScope, error) {
	safeID := SafeID(id)
	scope := ScopePersonal
	if resolver != nil {
		relPath := filepath.ToSlash(filepath.Join(kind, safeID, file))
		scope = resolver(kind, safeID, relPath)
	}
	if !scope.Valid() {
		return "", fmt.Errorf("invalid blob key scope %q for %s/%s/%s", scope, kind, safeID, file)
	}
	return scope, nil
}

// blobTarget derives (kind, id, file) for a core entity metadata or summary path under s.Dir.
func (s *Store) blobTarget(p string) (kind, id, file string, ok bool) {
	if s == nil || s.Dir == "" {
		return "", "", "", false
	}
	rel, err := filepath.Rel(s.Dir, p)
	if err != nil {
		return "", "", "", false
	}
	rel = filepath.ToSlash(rel)
	parts := splitSlashPath(rel)
	if len(parts) == 3 && (parts[2] == "meta.json" || parts[2] == "summary.md") {
		return parts[0], parts[1], parts[2], true
	}
	if len(parts) == 2 && (parts[0] == KindDoc || parts[0] == KindMeeting || parts[0] == KindEvent) {
		if base := parts[1]; len(base) > len(".json") && base[len(base)-len(".json"):] == ".json" {
			return parts[0], base[:len(base)-len(".json")], base, true
		}
	}
	return "", "", "", false
}

func splitSlashPath(rel string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(rel); i++ {
		if rel[i] == '/' {
			parts = append(parts, rel[start:i])
			start = i + 1
		}
	}
	parts = append(parts, rel[start:])
	return parts
}

func (s *Store) sealBlob(kind, id, file string, plaintext []byte) ([]byte, error) {
	codec, resolver := s.blobCodecConfig()
	if codec == nil {
		return plaintext, nil
	}
	scope, err := resolveBlobScope(resolver, kind, id, file)
	if err != nil {
		return nil, err
	}
	sealed, err := codec.Seal(context.Background(), scope, blobAAD(kind, id, file), plaintext)
	if err != nil {
		return nil, fmt.Errorf("seal %s/%s/%s: %w", kind, SafeID(id), file, err)
	}
	return sealed, nil
}

func (s *Store) openBlob(kind, id, file string, raw []byte) ([]byte, error) {
	codec, resolver := s.blobCodecConfig()
	if codec == nil {
		return raw, nil
	}
	scope, err := resolveBlobScope(resolver, kind, id, file)
	if err != nil {
		return nil, err
	}
	plain, err := codec.Open(context.Background(), scope, blobAAD(kind, id, file), raw)
	if err != nil {
		return nil, fmt.Errorf("open %s/%s/%s: %w", kind, SafeID(id), file, err)
	}
	return plain, nil
}

func (s *Store) readCodecJSONFor(kind, id, file, p string, out any) (bool, error) {
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return readJSON(p, out)
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	raw, err = s.openBlob(kind, id, file, raw)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

func (s *Store) readCodecJSON(p string, out any) (bool, error) {
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return readJSON(p, out)
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if kind, id, file, ok := s.blobTarget(p); ok {
		raw, err = s.openBlob(kind, id, file, raw)
		if err != nil {
			return false, err
		}
	}
	return true, json.Unmarshal(raw, out)
}

func (s *Store) readCodecJSONStrict(p string, out any) (bool, error) {
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return readRegularJSONStrict(p, out)
	}
	raw, ok, err := readRegularFileStrict(p)
	if err != nil || !ok {
		return false, err
	}
	if kind, id, file, ok := s.blobTarget(p); ok {
		raw, err = s.openBlob(kind, id, file, raw)
		if err != nil {
			return false, &fs.PathError{Op: "open metadata", Path: p, Err: err}
		}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, &fs.PathError{Op: "decode metadata", Path: p, Err: err}
	}
	return true, nil
}

func (s *Store) writeEntityJSON(kind, id, p string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data := append(raw, '\n')
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return writeFile(p, data)
	}
	file := filepath.Base(p)
	sealed, err := s.sealBlob(kind, id, file, data)
	if err != nil {
		return err
	}
	return writeFileRaw(p, sealed)
}

func (s *Store) writeEntityJSONExclusive(kind, id, p string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data := append(raw, '\n')
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return writeFileExclusive(p, data)
	}
	file := filepath.Base(p)
	sealed, err := s.sealBlob(kind, id, file, data)
	if err != nil {
		return err
	}
	return writeFileExclusive(p, sealed)
}

func (s *Store) readSummaryBytes(kind, id string) ([]byte, bool, error) {
	p := s.path(kind, id, "summary.md")
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return raw, true, nil
	}
	plain, err := s.openBlob(kind, id, "summary.md", raw)
	if err != nil {
		return nil, false, err
	}
	return plain, true, nil
}

func (s *Store) readSummaryBytesStrict(kind, id string) ([]byte, bool, error) {
	p := s.path(kind, id, "summary.md")
	raw, ok, err := readRegularFileStrict(p)
	if err != nil || !ok {
		return nil, false, err
	}
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return raw, true, nil
	}
	plain, err := s.openBlob(kind, id, "summary.md", raw)
	if err != nil {
		return nil, false, &fs.PathError{Op: "open summary", Path: p, Err: err}
	}
	return plain, true, nil
}

// OpenFileIfSealed decodes raw bytes through the configured BlobCodec when p is a codec-managed
// entity metadata or summary path. When no codec is configured or p is unmanaged, raw is returned unchanged.
func (s *Store) OpenFileIfSealed(p string, raw []byte) ([]byte, error) {
	return s.openFileIfSealed(p, raw)
}

// openFileIfSealed decodes raw bytes through the configured BlobCodec if p is a codec-managed
// entity metadata or summary path. When no codec is configured or p is unmanaged, raw is returned unchanged.
func (s *Store) openFileIfSealed(p string, raw []byte) ([]byte, error) {
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return raw, nil
	}
	kind, id, file, ok := s.blobTarget(p)
	if !ok {
		return raw, nil
	}
	return s.openBlob(kind, id, file, raw)
}

// readFileOpened reads p from disk and decodes it through BlobCodec when p is a codec-managed blob.
func (s *Store) readFileOpened(p string) ([]byte, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return s.openFileIfSealed(p, raw)
}

func (s *Store) writeSummaryBytes(kind, id string, plaintext []byte) error {
	p := s.path(kind, id, "summary.md")
	if err := checkSummaryBytes(p, plaintext); err != nil {
		return err
	}
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return writeFile(p, plaintext)
	}
	sealed, err := s.sealBlob(kind, id, "summary.md", plaintext)
	if err != nil {
		return err
	}
	return writeFileRaw(p, sealed)
}

type pendingContextEvent struct {
	ctx        context.Context
	del        bool
	kind       string
	id         string
	metaJSON   []byte
	summary    string
	hasSummary bool
}

// enterContextDefer defers ContextBackend callbacks while an outer Store lock (applyMu,
// ingestMu, chatMu, etc.) is held. Pair with a deferred leaveContextDefer registered
// *before* locking the outer mutex so flushing runs strictly after the outer lock unlocks.
func (s *Store) enterContextDefer() {
	if s == nil {
		return
	}
	s.ctxDeferMu.Lock()
	s.ctxDeferDepth++
	s.ctxDeferMu.Unlock()
}

func (s *Store) leaveContextDefer() {
	if s == nil {
		return
	}
	s.ctxDeferMu.Lock()
	if s.ctxDeferDepth > 0 {
		s.ctxDeferDepth--
	}
	var flush []pendingContextEvent
	if s.ctxDeferDepth == 0 && len(s.ctxDeferPending) > 0 {
		flush = s.ctxDeferPending
		s.ctxDeferPending = nil
	}
	s.ctxDeferMu.Unlock()
	for _, ev := range flush {
		if ev.del {
			s.dispatchContextDelete(ev.kind, ev.id, ev.ctx)
		} else {
			s.dispatchContextPut(ev.kind, ev.id, ev.metaJSON, ev.summary, ev.hasSummary, ev.ctx)
		}
	}
}

// notifyContextPut invokes ContextBackend.PutEntity strictly after the local commit
// and after all Store locks have been released.
func (s *Store) notifyContextPut(kind, id string, metaJSON []byte, summary string, hasSummary bool, callCtx ...context.Context) {
	if backend, _ := s.contextBackendConfig(); backend == nil {
		return
	}
	s.ctxDeferMu.Lock()
	if s.ctxDeferDepth > 0 {
		var metaCopy []byte
		if len(metaJSON) > 0 {
			metaCopy = append([]byte(nil), metaJSON...)
		}
		s.ctxDeferPending = append(s.ctxDeferPending, pendingContextEvent{
			ctx:        callbackParent(callCtx),
			kind:       kind,
			id:         id,
			metaJSON:   metaCopy,
			summary:    summary,
			hasSummary: hasSummary,
		})
		s.ctxDeferMu.Unlock()
		return
	}
	s.ctxDeferMu.Unlock()
	s.dispatchContextPut(kind, id, metaJSON, summary, hasSummary, callCtx...)
}

func (s *Store) dispatchContextPut(kind, id string, metaJSON []byte, summary string, hasSummary bool, callCtx ...context.Context) {
	backend, errHandler := s.contextBackendConfig()
	if backend == nil {
		return
	}
	ref, err := ParseEntityRef(ContextEntityKind(kind), ContextEntityID(id))
	if err != nil {
		if errHandler != nil {
			errHandler("put", EntityRef{Kind: ContextEntityKind(kind), ID: ContextEntityID(id)}, err)
		}
		return
	}
	env, err := s.buildEntityEnvelope(string(ref.Kind), string(ref.ID), metaJSON, summary, hasSummary)
	if err != nil {
		if errHandler != nil {
			errHandler("put", ref, err)
		}
		return
	}
	ctx, cancel := contextCallbackContext(callCtx)
	defer cancel()
	if err := backend.PutEntity(ctx, env); err != nil && errHandler != nil {
		errHandler("put", ref, err)
	}
}

// notifyContextDelete invokes ContextBackend.DeleteEntity strictly after the local removal
// and after all Store locks have been released.
func (s *Store) notifyContextDelete(kind, id string, callCtx ...context.Context) {
	if backend, _ := s.contextBackendConfig(); backend == nil {
		return
	}
	s.ctxDeferMu.Lock()
	if s.ctxDeferDepth > 0 {
		s.ctxDeferPending = append(s.ctxDeferPending, pendingContextEvent{
			ctx:  callbackParent(callCtx),
			del:  true,
			kind: kind,
			id:   id,
		})
		s.ctxDeferMu.Unlock()
		return
	}
	s.ctxDeferMu.Unlock()
	s.dispatchContextDelete(kind, id, callCtx...)
}

func (s *Store) dispatchContextDelete(kind, id string, callCtx ...context.Context) {
	backend, errHandler := s.contextBackendConfig()
	if backend == nil {
		return
	}
	ref, err := ParseEntityRef(ContextEntityKind(kind), ContextEntityID(id))
	if err != nil {
		if errHandler != nil {
			errHandler("delete", EntityRef{Kind: ContextEntityKind(kind), ID: ContextEntityID(id)}, err)
		}
		return
	}
	ctx, cancel := contextCallbackContext(callCtx)
	defer cancel()
	if err := backend.DeleteEntity(ctx, ref); err != nil && errHandler != nil {
		errHandler("delete", ref, err)
	}
}

func (s *Store) buildEntityEnvelope(kind, id string, metaJSON []byte, summary string, hasSummary bool) (EntityEnvelope, error) {
	env := EntityEnvelope{
		Kind: ContextEntityKind(kind),
		ID:   ContextEntityID(id),
	}
	if len(metaJSON) > 0 {
		env.MetaJSON = append([]byte(nil), metaJSON...)
	} else {
		// Summary-only or refresh mutation: read the committed metadata unlocked (safe because all Store locks are released).
		raw, ok, err := s.readEntityMetaBytes(kind, id)
		if err != nil {
			return EntityEnvelope{}, err
		}
		if ok {
			env.MetaJSON = raw
		}
	}
	if hasSummary {
		env.Summary = summary
	} else if kind == KindChat || kind == KindPerson || kind == KindProject || kind == KindTopic || kind == KindRecording {
		raw, ok, err := s.readSummaryBytes(kind, id)
		if err != nil {
			return EntityEnvelope{}, err
		}
		if ok {
			env.Summary = string(raw)
		}
	}
	if len(env.MetaJSON) > 0 {
		var hdr struct {
			Name     string    `json:"name"`
			Title    string    `json:"title"`
			Summary  string    `json:"summary"`
			Updated  time.Time `json:"updated"`
			LastAt   time.Time `json:"last_at"`
			LastSeen time.Time `json:"last_seen"`
			At       time.Time `json:"at"`
			Seen     time.Time `json:"seen"`
			Created  time.Time `json:"created"`
		}
		if json.Unmarshal(env.MetaJSON, &hdr) == nil {
			env.Name = hdr.Name
			if env.Name == "" {
				env.Name = hdr.Title
			}
			if env.Summary == "" && hdr.Summary != "" {
				env.Summary = hdr.Summary
			}
			for _, ts := range []time.Time{hdr.Updated, hdr.LastAt, hdr.LastSeen, hdr.At, hdr.Seen, hdr.Created} {
				if !ts.IsZero() {
					env.UpdatedAt = ts
					break
				}
			}
		}
	}
	if env.UpdatedAt.IsZero() {
		env.UpdatedAt = time.Now().UTC()
	}
	return env, nil
}

func (s *Store) readEntityMetaBytes(kind, id string) ([]byte, bool, error) {
	p := s.entityPath(kind, id)
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	codec, _ := s.blobCodecConfig()
	if codec == nil {
		return raw, true, nil
	}
	plain, err := s.openBlob(kind, id, filepath.Base(p), raw)
	if err != nil {
		return nil, false, err
	}
	return plain, true, nil
}

// SearchExternalContext queries the configured ContextBackend for external context hits.
// When no ContextBackend is configured, it returns (nil, nil).
func (s *Store) SearchExternalContext(ctx context.Context, q ContextQuery) ([]ContextHit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := q.Validate(); err != nil {
		return nil, err
	}
	backend, _ := s.contextBackendConfig()
	if backend == nil {
		return nil, nil
	}
	hits, err := backend.SearchContext(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, h := range hits {
		if !h.Valid() {
			return nil, fmt.Errorf("invalid external context hit %q/%q", h.Kind, h.ID)
		}
	}
	return hits, nil
}
