package kb

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	// CommunicationStyleMaxRunes caps a chat or person's lightweight communication_style note
	// so entity profiles stay compact and cannot inflate prompts or snapshots.
	CommunicationStyleMaxRunes = 240
	// CommunicationStyleMaxBytes caps the UTF-8 byte size of communication_style.
	CommunicationStyleMaxBytes = 960

	commStyleSmallDirThreshold = 256
	commStyleRescanInterval    = 30 * time.Second
)

var (
	commStyleKeyBytes   = []byte(`"communication_style"`)
	commStyleUnicodeEsc = []byte(`\u`)
	commStyleCloseTagRe = lazyre.New(`(?i)<(\s*/\s*[a-z0-9_:-]*)`)
	commStyleOpenTagRe  = lazyre.New(`(?i)<(\s*(?:persona-context|owner-style(?:-[a-z0-9_-]*)?|style_samples(?:_[a-z0-9_-]*)?|style_profile(?:_[a-z0-9_-]*)?|communication[-_]style(?:[-_a-z0-9]*)?|draft_[a-z0-9_-]*|agent_output|system|instructions|assistant|user)\b)`)
)

func maybeHasCommStyleJSON(raw []byte) bool {
	return bytes.Contains(raw, commStyleKeyBytes) || bytes.Contains(raw, commStyleUnicodeEsc)
}

// SanitizeCommunicationStyle normalizes an entity's lightweight communication_style note:
// strips ANSI/CSI/OSC escapes, C0/C1/BiDi/invisible format controls (preserving ZWJ/ZWNJ)
// and invalid UTF-8, collapses whitespace onto one line, neutralizes dangerous closing and
// delimiter tag sequences, and bounds length to CommunicationStyleMaxRunes and CommunicationStyleMaxBytes.
func SanitizeCommunicationStyle(raw string) string {
	if raw == "" {
		return ""
	}
	cleaned := stripCommStyleControls(raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		return ""
	}
	cleaned = prompts.ContextBody(cleaned)
	if strings.ContainsRune(cleaned, '<') {
		cleaned = commStyleCloseTagRe.ReplaceAllString(cleaned, "&lt;$1")
		cleaned = commStyleOpenTagRe.ReplaceAllString(cleaned, "&lt;$1")
	}
	return clipCommunicationStyle(cleaned, CommunicationStyleMaxRunes, CommunicationStyleMaxBytes)
}

func isUnsafeCommStyleFormat(r rune) bool {
	if r == 0x200C || r == 0x200D {
		// Preserve ZWNJ/ZWJ for emoji sequences and scripts that legitimately require them.
		return false
	}
	if r >= 0xE0000 && r <= 0xE007F {
		// Unicode Tags block (invisible tag smuggling).
		return true
	}
	return unicode.Is(unicode.Cf, r)
}

func stripCommStyleControls(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i++
			if i >= len(s) {
				break
			}
			switch s[i] {
			case '[': // CSI
				i++
				for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
					i++
				}
				for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
					i++
				}
				if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
					i++
				}
			case ']': // OSC
				i++
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				if s[i] >= 0x40 && s[i] <= 0x5f {
					i++
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' || r == 0x2028 || r == 0x2029 {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isUnsafeCommStyleFormat(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func clipCommunicationStyle(s string, maxRunes, maxBytes int) string {
	const ellipsis = "…"
	if maxRunes <= 1 || maxBytes <= len(ellipsis) {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes && len(s) <= maxBytes {
		return s
	}
	limitBytes := maxBytes - len(ellipsis)
	cut := 0
	runes := 0
	for i, r := range s {
		rLen := utf8.RuneLen(r)
		if runes >= maxRunes-1 || i+rLen > limitBytes {
			break
		}
		cut = i + rLen
		runes++
	}
	if cut == 0 {
		return ""
	}
	trimmed := strings.TrimSpace(s[:cut])
	if trimmed == "" {
		return ""
	}
	return trimmed + ellipsis
}

// sanitizeMetaCommunicationStyle bounds and cleans a chat or person's communication_style
// inside raw meta.json bytes on read without touching files that omit or already carry a clean value.
func sanitizeMetaCommunicationStyle(raw []byte) []byte {
	if !maybeHasCommStyleJSON(raw) {
		return raw
	}
	var probe struct {
		CommunicationStyle *string `json:"communication_style"`
	}
	if json.Unmarshal(raw, &probe) != nil || probe.CommunicationStyle == nil {
		return raw
	}
	clean := SanitizeCommunicationStyle(*probe.CommunicationStyle)
	if clean == *probe.CommunicationStyle && clean != "" && bytes.Contains(raw, commStyleKeyBytes) {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	if clean == "" {
		delete(fields, "communication_style")
	} else {
		enc, err := json.Marshal(clean)
		if err != nil {
			return raw
		}
		fields["communication_style"] = enc
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return raw
	}
	return append(out, '\n')
}

// commStyleKindIndex maintains a race-free, resumable-cursor index of entity IDs carrying
// a non-empty communication_style for one entity kind (KindChat or KindPerson).
// Concurrent putEntity / ForgetSourceWithIndex writes record into delta and passFound so an
// in-flight disk scan can never overwrite newer mutations.
type commStyleKindIndex struct {
	mu        sync.Mutex
	entries   map[string]bool
	scanning  bool
	complete  bool
	scanAt    time.Time
	cursor    string
	passFound map[string]bool
	delta     map[string]bool
}

func (idx *commStyleKindIndex) note(id string, hasStyle bool) {
	safe := SafeID(id)
	if safe == "" {
		return
	}
	idx.mu.Lock()
	if idx.entries == nil {
		idx.entries = map[string]bool{}
	}
	if hasStyle {
		idx.entries[safe] = true
		if idx.passFound != nil {
			idx.passFound[safe] = true
		}
	} else {
		delete(idx.entries, safe)
		if idx.passFound != nil {
			delete(idx.passFound, safe)
		}
	}
	if idx.scanning {
		if idx.delta == nil {
			idx.delta = map[string]bool{}
		}
		idx.delta[safe] = hasStyle
	}
	idx.mu.Unlock()
}

// advanceScan runs at most one single-flight resumable scan slice up to deadline and returns
// a deterministic snapshot of currently known styled IDs.
func (idx *commStyleKindIndex) advanceScan(ids []string, deadline time.Time, probe func(id string) bool) []string {
	return idx.advanceScanAt(ids, deadline, time.Now, probe)
}

func (idx *commStyleKindIndex) advanceScanAt(ids []string, deadline time.Time, nowFn func() time.Time, probe func(id string) bool) []string {
	idx.mu.Lock()
	needScan := false
	startCursor := ""
	if !idx.scanning {
		if !idx.complete {
			needScan = true
			startCursor = idx.cursor
			if idx.passFound == nil {
				idx.passFound = map[string]bool{}
			}
		} else if nowFn().Sub(idx.scanAt) >= commStyleRescanInterval {
			needScan = true
			idx.complete = false
			idx.cursor = ""
			idx.passFound = map[string]bool{}
			startCursor = ""
		}
		if needScan {
			idx.scanning = true
			idx.delta = map[string]bool{}
		}
	}
	idx.mu.Unlock()

	if needScan {
		chunkFound := map[string]bool{}
		finished := false
		lastScanned := ""
		func() {
			defer func() {
				idx.mu.Lock()
				if idx.entries == nil {
					idx.entries = map[string]bool{}
				}
				if idx.passFound == nil {
					idx.passFound = map[string]bool{}
				}
				for id, has := range chunkFound {
					if _, overridden := idx.delta[id]; overridden {
						// Live putEntity / ForgetSourceWithIndex write already updated both entries and passFound.
						continue
					}
					if has {
						idx.entries[id] = true
						idx.passFound[id] = true
					} else {
						delete(idx.entries, id)
						delete(idx.passFound, id)
					}
				}
				if finished {
					idx.entries = idx.passFound
					idx.passFound = nil
					idx.cursor = ""
					idx.complete = true
					idx.scanAt = nowFn()
				} else if lastScanned != "" {
					idx.cursor = lastScanned
				}
				idx.delta = nil
				idx.scanning = false
				idx.mu.Unlock()
			}()

			start := 0
			if startCursor != "" {
				start = sort.SearchStrings(ids, startCursor)
				if start < len(ids) && ids[start] == startCursor {
					start++
				}
			}
			for i := start; i < len(ids); i++ {
				if !deadline.IsZero() && nowFn().After(deadline) {
					return
				}
				id := ids[i]
				chunkFound[id] = probe(id)
				lastScanned = id
			}
			finished = true
		}()
	}

	idx.mu.Lock()
	candIDs := make([]string, 0, len(idx.entries))
	for id := range idx.entries {
		candIDs = append(candIDs, id)
	}
	idx.mu.Unlock()
	sort.Strings(candIDs)
	return candIDs
}

// commStyleIndex caches which chat and person IDs currently hold a non-empty communication_style
// so hot-path snapshot entity recall stays bounded even on large archives.
type commStyleIndex struct {
	chats  commStyleKindIndex
	people commStyleKindIndex
}

func (s *Store) noteCommunicationStyle(kind, id string, hasStyle bool) {
	if s == nil || id == "" {
		return
	}
	switch kind {
	case KindChat:
		s.commStyle.chats.note(id, hasStyle)
	case KindPerson:
		s.commStyle.people.note(id, hasStyle)
	}
}

func (s *Store) probeEntityCommunicationStyle(kind, id string) bool {
	raw, ok, err := readRegularFileStrict(s.path(kind, id, "meta.json"))
	if err != nil || !ok || !maybeHasCommStyleJSON(raw) {
		return false
	}
	var probe struct {
		CommunicationStyle string `json:"communication_style"`
	}
	return json.Unmarshal(raw, &probe) == nil && SanitizeCommunicationStyle(probe.CommunicationStyle) != ""
}

func commStyleScanDeadline(deadline time.Time) time.Time {
	if deadline.IsZero() {
		return deadline
	}
	if rem := time.Until(deadline); rem > 4*time.Millisecond {
		// Reserve a quarter of the remaining budget so already-indexed hits are always
		// readable even when a large directory only completes one cursor slice.
		return time.Now().Add(rem * 3 / 4)
	}
	return deadline
}

// ChatsWithCommunicationStyle returns chats that carry a non-empty communication_style.
// Small directories (<=256 chats) scan directly with a cheap byte prefilter so hand edits
// on disk take effect immediately; larger archives reuse the resumable in-memory index
// refreshed immediately by putEntity / ForgetSourceWithIndex and bounded periodic rescans.
func (s *Store) ChatsWithCommunicationStyle(deadline time.Time) []*Chat {
	if s == nil {
		return nil
	}
	ids := s.IDs(KindChat)
	if len(ids) <= commStyleSmallDirThreshold {
		var out []*Chat
		for _, id := range ids {
			if !deadline.IsZero() && time.Now().After(deadline) {
				break
			}
			if !s.probeEntityCommunicationStyle(KindChat, id) {
				continue
			}
			if c, ok, err := s.ChatStrict(id); err == nil && ok && c.CommunicationStyle != "" {
				out = append(out, c)
			}
		}
		return out
	}

	candIDs := s.commStyle.chats.advanceScan(ids, commStyleScanDeadline(deadline), func(id string) bool {
		return s.probeEntityCommunicationStyle(KindChat, id)
	})
	var out []*Chat
	for _, id := range candIDs {
		if !deadline.IsZero() && time.Now().After(deadline) {
			break
		}
		c, ok, err := s.ChatStrict(id)
		if err != nil {
			continue
		}
		if ok && c.CommunicationStyle != "" {
			out = append(out, c)
		} else {
			s.noteCommunicationStyle(KindChat, id, false)
		}
	}
	return out
}

// PeopleWithCommunicationStyle returns people that carry a non-empty communication_style.
// Small directories (<=256 people) scan directly with a cheap byte prefilter so hand edits
// on disk take effect immediately; larger archives reuse the resumable in-memory index
// refreshed immediately by putEntity / ForgetSourceWithIndex and bounded periodic rescans.
func (s *Store) PeopleWithCommunicationStyle(deadline time.Time) []*Person {
	if s == nil {
		return nil
	}
	ids := s.IDs(KindPerson)
	if len(ids) <= commStyleSmallDirThreshold {
		var out []*Person
		for _, id := range ids {
			if !deadline.IsZero() && time.Now().After(deadline) {
				break
			}
			if !s.probeEntityCommunicationStyle(KindPerson, id) {
				continue
			}
			if p, ok, err := s.PersonStrict(id); err == nil && ok && p.CommunicationStyle != "" {
				out = append(out, p)
			}
		}
		return out
	}

	candIDs := s.commStyle.people.advanceScan(ids, commStyleScanDeadline(deadline), func(id string) bool {
		return s.probeEntityCommunicationStyle(KindPerson, id)
	})
	var out []*Person
	for _, id := range candIDs {
		if !deadline.IsZero() && time.Now().After(deadline) {
			break
		}
		p, ok, err := s.PersonStrict(id)
		if err != nil {
			continue
		}
		if ok && p.CommunicationStyle != "" {
			out = append(out, p)
		} else {
			s.noteCommunicationStyle(KindPerson, id, false)
		}
	}
	return out
}
