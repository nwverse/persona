// Package mentions holds the portable Feishu group-mention wake recognition algorithm: the
// short-lived claim ledger, question matching, group snapshots and owner-history lookup. It has
// no dependency on Persona Core; the host (server/internal/modules/lark/mentions for the built-in
// module and the standalone Lark extension) supplies the bot client, owner grants, text parsers
// and the handoff sink through the interfaces in this package.
//
//persona:layer library
package mentions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Shared data shapes live in the contract wire package; these aliases keep the algorithm's
// vocabulary local and identical for the built-in module and the extension.
// Owner identifies the paired owner and the pairing time the ledger is scoped to.
type Owner struct {
	id       string
	chatID   string
	pairedAt time.Time
}

// NewOwner constructs the paired owner identity.
func NewOwner(id, chatID string, pairedAt time.Time) Owner {
	return Owner{id: id, chatID: chatID, pairedAt: pairedAt}
}

// Key scopes a wake entry to one app, paired owner, chat and normalized question digest.
type Key struct {
	app      string
	owner    string
	chat     string
	pairedAt time.Time
	question [32]byte
}

// Anchor is the message the wake source points at; ID is empty when no official anchor is known.
type Anchor struct {
	id     string
	thread string
	at     time.Time
	native bool
}

func samePair(a, b Key) bool {
	return a.app == b.app && a.owner == b.owner && a.pairedAt.Equal(b.pairedAt)
}

func sameChat(a, b Key) bool {
	return samePair(a, b) && a.chat == b.chat
}

const (
	// Window is the correlation window around the wake event.
	Window = 15 * time.Second
	// Wait is how long a non-invited wake waits for the official message event.
	Wait = 1500 * time.Millisecond
	// TTL is how long ledger entries and pair snapshots are retained.
	TTL = 5 * time.Minute
	// Most is the bounded number of ledger entries kept.
	Most = 1024

	chatSnapshotTTL = 45 * time.Second
)

var (
	openChatID    = regexp.MustCompile(`^oc_[A-Za-z0-9_-]{1,253}$`)
	openMessageID = regexp.MustCompile(`^om_[A-Za-z0-9_-]{1,253}$`)
	localID       = regexp.MustCompile(`^[1-9][0-9]{0,31}$`)
)

// SyntheticPrefix marks sources that have no official open-platform message id.
const SyntheticPrefix = "bw_"

// ReadCommand extracts the question after a leading "/read" command. The platform parser stays
// with the host so the same command grammar serves every caller.
type ReadCommand func(text string) (rest string, ok bool)

// NormalizeQuestion strips a leading read command and collapses whitespace, exactly as the
// ledger key and history comparison did before the extraction.
func NormalizeQuestion(text string, read ReadCommand) string {
	if read != nil {
		if question, ok := read(text); ok {
			text = question
		}
	}
	return strings.Join(strings.Fields(text), " ")
}

type entry struct {
	key     Key
	localID string
	anchor  Anchor
	until   time.Time
}

type pair struct {
	app, owner string
}

type chatSnapshot struct {
	at, pairedAt time.Time
	chats        map[string]bool
}

// Ledger holds only identifiers, timestamps and digests. All decisions that transfer a source
// to one ingress run under the same lock.
type Ledger struct {
	mu      sync.Mutex
	entries []entry
	chats   map[pair]chatSnapshot
	changed chan struct{}
}

// NewLedger returns an empty ledger.
func NewLedger() *Ledger { return &Ledger{} }

func (s *Ledger) prune(now time.Time) {
	s.entries = slices.DeleteFunc(s.entries, func(e entry) bool { return !e.until.After(now) })
}

func (s *Ledger) add(e entry, now time.Time) {
	e.until = now.Add(TTL)
	s.entries = append(s.entries, e)
	if len(s.entries) > Most {
		s.entries = slices.Delete(s.entries, 0, 1)
	}
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

// Start records the connector's local message id before its history lookup, so a redelivery
// cannot run the resolution twice. It reports whether this is the first sighting.
func (s *Ledger) Start(key Key, id string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	for _, e := range s.entries {
		if e.localID == id && samePair(e.key, key) {
			return false
		}
	}
	s.add(entry{key: key, localID: id}, now)
	return true
}

// Claim records the final source anchor for a wake and rejects a source already claimed.
func (s *Ledger) Claim(key Key, localID string, anchor Anchor, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	for _, e := range s.entries {
		if !sameChat(e.key, key) || e.anchor.id == "" {
			continue
		}
		if e.anchor.id == anchor.id && (e.anchor.native || e.localID != "") {
			return false
		}
		if e.anchor.native && e.key.question == key.question && IsSynthetic(anchor.id) &&
			e.anchor.at.Sub(anchor.at).Abs() <= Window {
			return false
		}
	}
	s.add(entry{key: key, localID: localID, anchor: anchor}, now)
	return true
}

// Observe records an official message even when its group has no native route. It reports whether
// the official event was already known.
func (s *Ledger) Observe(key Key, anchor Anchor, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	for _, e := range s.entries {
		if e.localID == "" || e.anchor.id == "" {
			continue
		}
		if sameChat(e.key, key) && (e.anchor.id == anchor.id ||
			e.key.question == key.question && IsSynthetic(e.anchor.id) &&
				e.anchor.at.Sub(anchor.at).Abs() <= Window) {
			return true
		}
	}
	for i := range s.entries {
		if e := &s.entries[i]; e.localID == "" && e.key == key && e.anchor.id == anchor.id {
			e.anchor.native = e.anchor.native || anchor.native
			return false
		}
	}
	s.add(entry{key: key, anchor: anchor}, now)
	return false
}

// Wait blocks until an official anchor for the key arrives or the context ends. When the key has
// no chat, distinct chats within the window are ambiguous and reported.
func (s *Ledger) Wait(ctx context.Context, key Key, at time.Time, now func() time.Time) (chat string, anchor Anchor, ambiguous bool) {
	for {
		s.mu.Lock()
		s.prune(now())
		var match Anchor
		chat = key.chat
		for _, e := range s.entries {
			if e.localID != "" {
				continue
			}
			if key.chat != "" {
				if e.key == key {
					match = nearerAnchor(match, e.anchor, at)
				}
				continue
			}
			if !samePair(key, e.key) || e.key.question != key.question || !openChatID.MatchString(e.key.chat) ||
				e.anchor.at.Sub(at).Abs() > Window {
				continue
			}
			if match.id != "" && (chat != e.key.chat || match.id != e.anchor.id) {
				s.mu.Unlock()
				return "", Anchor{}, true
			}
			chat, match = e.key.chat, e.anchor
		}
		if match.id != "" || ctx.Err() != nil {
			s.mu.Unlock()
			return chat, match, false
		}
		if s.changed == nil {
			s.changed = make(chan struct{})
		}
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
	}
}

// nearerAnchor picks the nearest candidate within the window and clears the id on a tie.
func nearerAnchor(best, other Anchor, at time.Time) Anchor {
	distance := other.at.Sub(at).Abs()
	if distance > Window {
		return best
	}
	if best.id == "" && best.at.IsZero() || distance < best.at.Sub(at).Abs() {
		return other
	}
	if other.id != best.id && distance == best.at.Sub(at).Abs() {
		best.id = "" // An ambiguous timestamp must not choose a reply target.
	}
	return best
}

// RememberChats stores the group list for one pairing. Snapshots are replaced under the lock and
// never mutated afterwards.
func (s *Ledger) RememberChats(app string, owner Owner, list []Chat, at time.Time) {
	chats := make(map[string]bool, len(list))
	for _, chat := range list {
		if id := chat.id; openChatID.MatchString(id) {
			chats[id] = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for p, snapshot := range s.chats {
		if at.Sub(snapshot.at) >= chatSnapshotTTL {
			delete(s.chats, p)
		}
	}
	if s.chats == nil {
		s.chats = make(map[pair]chatSnapshot)
	}
	p := pair{app: app, owner: owner.id}
	if !s.chats[p].at.After(at) {
		s.chats[p] = chatSnapshot{at: at, pairedAt: owner.pairedAt, chats: chats}
	}
}

// PriorChats returns the snapshot for the same pairing while it is fresh.
func (s *Ledger) PriorChats(app string, owner Owner, now time.Time) map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := pair{app: app, owner: owner.id}
	snapshot := s.chats[p]
	if !snapshot.pairedAt.Equal(owner.pairedAt) || now.Sub(snapshot.at) >= chatSnapshotTTL {
		return nil
	}
	return snapshot.chats
}

// NewKey builds the digest key for a request or official event.
func NewKey(app string, owner Owner, chat, question string, read ReadCommand) Key {
	return Key{
		app:      app,
		owner:    owner.id,
		pairedAt: owner.pairedAt.UTC(),
		chat:     chat,
		question: sha256.Sum256([]byte(NormalizeQuestion(question, read))),
	}
}

// Digest is the short id used for invitation notices and synthetic sources.
func Digest(key Key, localID string) string {
	sum := sha256.Sum256([]byte(key.app + "|" + key.owner + "|" + localID))
	return hex.EncodeToString(sum[:16])
}

// SyntheticID returns the deterministic source id used when no open-platform anchor exists.
func SyntheticID(key Key, localID string) string {
	return SyntheticPrefix + Digest(key, localID)
}

// IsSynthetic reports whether id was minted by SyntheticID.
func IsSynthetic(id string) bool { return strings.HasPrefix(id, SyntheticPrefix) }
