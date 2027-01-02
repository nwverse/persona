package todolist

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// CursorSnapshotTTL bounds how long a pagination cursor snapshot may serve continuation pages.
	CursorSnapshotTTL = 30 * time.Second
	// CursorSnapshotMaxEntries caps the number of pinned pagination snapshots kept in memory.
	CursorSnapshotMaxEntries = 4
	// CursorSnapshotMaxBytes keeps retained pagination snapshots strictly under 6 MiB total.
	CursorSnapshotMaxBytes = 6 << 20
)

type cursorSnapshotEntry[T any] struct {
	token     string
	query     string
	language  i18n.Lang
	dedup     string
	expiresAt time.Time
	bytes     int
	value     T
}

type cursorSnapshotStore[T any] struct {
	mu         sync.Mutex
	entries    []cursorSnapshotEntry[T] // least recently used first, most recently used last
	totalBytes int
	seq        uint64
	prefix     string
	maxEntries int
	maxBytes   int
	ttl        time.Duration
}

func newCursorSnapshotStore[T any](maxEntries, maxBytes int, ttl time.Duration) *cursorSnapshotStore[T] {
	var salt [8]byte
	_, _ = rand.Read(salt[:])
	return &cursorSnapshotStore[T]{
		prefix:     hex.EncodeToString(salt[:]),
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		ttl:        ttl,
	}
}

func (s *cursorSnapshotStore[T]) pruneLocked(now time.Time) {
	if len(s.entries) == 0 {
		return
	}
	kept := s.entries[:0]
	for _, entry := range s.entries {
		if now.Before(entry.expiresAt) {
			kept = append(kept, entry)
		} else {
			s.totalBytes -= entry.bytes
		}
	}
	clear(s.entries[len(kept):])
	s.entries = kept
}

func (s *cursorSnapshotStore[T]) lookup(token, query string, lang i18n.Lang, now time.Time, match func(T) bool) (T, bool) {
	var zero T
	if token == "" {
		return zero, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	i := slices.IndexFunc(s.entries, func(e cursorSnapshotEntry[T]) bool {
		return e.token == token && e.query == query && e.language == lang
	})
	if i < 0 {
		return zero, false
	}
	entry := s.entries[i]
	if match != nil && !match(entry.value) {
		return zero, false
	}
	if i != len(s.entries)-1 {
		s.entries = append(slices.Delete(s.entries, i, i+1), entry)
	}
	return entry.value, true
}

func (s *cursorSnapshotStore[T]) pin(query string, lang i18n.Lang, dedup string, value T, sizeBytes int, now time.Time) string {
	if sizeBytes <= 0 || sizeBytes >= s.maxBytes {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	if dedup != "" {
		if i := slices.IndexFunc(s.entries, func(e cursorSnapshotEntry[T]) bool {
			return e.query == query && e.language == lang && e.dedup == dedup
		}); i >= 0 {
			entry := s.entries[i]
			if i != len(s.entries)-1 {
				s.entries = append(slices.Delete(s.entries, i, i+1), entry)
			}
			return entry.token
		}
	}
	for len(s.entries) > 0 && (len(s.entries) >= s.maxEntries || s.totalBytes+sizeBytes >= s.maxBytes) {
		s.totalBytes -= s.entries[0].bytes
		s.entries = slices.Delete(s.entries, 0, 1)
	}
	if len(s.entries) >= s.maxEntries || s.totalBytes+sizeBytes >= s.maxBytes {
		return ""
	}
	token := s.tokenFor(query, lang, dedup)
	s.entries = append(s.entries, cursorSnapshotEntry[T]{
		token:     token,
		query:     query,
		language:  lang,
		dedup:     dedup,
		expiresAt: now.Add(s.ttl),
		bytes:     sizeBytes,
		value:     value,
	})
	s.totalBytes += sizeBytes
	return token
}

// tokenFor names a pinned snapshot. A snapshot with a dedup key gets the same token whenever the same query and
// language pin the same content again, after its entry expired or was evicted too: the page that carries the token in
// next_cursor keeps its bytes and its ETag, so an unchanged list still answers 304. The process salt keeps tokens
// unguessable across restarts. Without a dedup key every pin is a new snapshot with a token of its own.
func (s *cursorSnapshotStore[T]) tokenFor(query string, lang i18n.Lang, dedup string) string {
	if dedup == "" {
		s.seq++
		return fmt.Sprintf("%s%08x", s.prefix, s.seq)
	}
	sum := sha256.Sum256([]byte(s.prefix + "\x00" + query + "\x00" + string(lang) + "\x00" + dedup))
	return s.prefix + "d" + hex.EncodeToString(sum[:12])
}

func (s *cursorSnapshotStore[T]) stats(now time.Time) (count, totalBytes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	return len(s.entries), s.totalBytes
}
