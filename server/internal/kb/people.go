package kb

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// updatePerson is a person's read-modify-write: under personMu it reads people/<id>/meta.json again, lets f change the
// fields its caller owns and writes it back (putEntity, manual as the caller's), so concurrent writers (an archive run
// and a history import noting senders, compression linking projects, an edit) each keep what the others wrote. A
// person not on disk is create's (nil: left alone, nothing is written). f returns whether to write. It returns the
// person as changed (as written when it wrote), nil when there was none, and whether it was written.
func (s *Store) updatePerson(id string, manual bool, create func() *Person, f func(p *Person) bool, replay ...replayMetadataEdit) (*Person, bool, error) {
	s.enterContextDefer()
	defer s.leaveContextDefer()
	s.personMu.Lock()
	defer s.personMu.Unlock()
	var p *Person
	var ok bool
	if len(replay) != 0 && replay[0].opID != "" {
		var err error
		p, ok, err = s.PersonStrict(id)
		if err != nil {
			return nil, false, err
		}
	} else {
		p, ok = s.Person(id)
	}
	if !ok {
		if create == nil {
			return nil, false, nil
		}
		p = create()
	}
	if !f(p) {
		return p, false, nil
	}
	written, err := s.putEntityWritten(KindPerson, id, p, &p.Tagging, manual, replay...)
	if err != nil {
		return p, false, err
	}
	return p, written, nil
}

// externalPeople is a roster view; it never removes historical associations from metadata.
func (e *Engine) externalPeople(ids []string) []string {
	var out []string
	for _, id := range ids {
		p, ok := e.Store.Person(id)
		if !ok || (p.Status != "ignored" && p.Status != "self") {
			out = append(out, id)
		}
	}
	return out
}

func (e *Engine) notePersonNote(c *Chat, name, note string) {
	_, _ = e.notePersonNoteWritten(c, name, note)
}

func (e *Engine) notePersonNoteWritten(c *Chat, name, note string) (string, bool) {
	name, note = strings.TrimSpace(name), strings.TrimSpace(note)
	if name == "" || note == "" {
		return "", false
	}
	normalized := oneLine(note)
	for _, pid := range c.People {
		named := false
		p, written, _ := e.Store.updatePerson(pid, false, nil, func(p *Person) bool {
			if p.Status == "ignored" {
				return false
			}
			if named = p.Name == name; named {
				if p.Note == normalized {
					return false
				}
				p.Note = normalized
			}
			return named
		})
		if named {
			if written {
				e.index(KindPerson, p.ID, p.Name, p.Tagging, p.Note, p.LastSeen)
				return p.ID, true
			}
			return p.ID, false
		}
	}
	return "", false
}

// WritePersonSummary renders people/<id>/summary.md from what is known (no model call): who, where, which projects,
// and the DM's context.
func (e *Engine) WritePersonSummary(pid string) {
	_ = e.writePersonSummary(pid)
}

// refreshGroupMemberSummaries updates existing summary.md files for people in a group whose name or presence on disk
// just changed. Callers must not hold chatMu or personMu.
func (e *Engine) refreshGroupMemberSummaries(people []string) {
	for _, pid := range people {
		if fileExists(e.Store.path(KindPerson, pid, "summary.md")) {
			e.WritePersonSummary(pid)
		}
	}
}

func (e *Engine) writePersonSummary(pid string) error {
	return e.savePersonSummary(pid, true)
}

func (e *Engine) savePersonSummary(pid string, retain bool) error {
	e.Store.enterContextDefer()
	defer e.Store.leaveContextDefer()
	e.Store.personMu.Lock()
	defer e.Store.personMu.Unlock()
	p, ok, err := e.Store.PersonStrict(pid)
	if err != nil {
		return err
	}
	if !ok || p.Status == "ignored" {
		return nil
	}
	profiles, err := e.Store.readProfiles(pid)
	if err != nil {
		return err
	}
	return e.Store.saveSummary(KindPerson, pid, e.renderPersonSummary(p, profiles), false, retain)
}

func (e *Engine) renderPersonSummary(p *Person, profiles map[string]storedProfile) string {
	var b strings.Builder
	lang := e.ownerLang()
	owner := strings.TrimSpace(e.ownerName())
	if owner == "" {
		owner = i18n.T(lang, "hub-kb.person_owner_fallback")
	}
	fmt.Fprintf(&b, "# %s\n\n", p.Name)
	if p.Pinned != "" {
		fmt.Fprintf(&b, "%s\n%s\n\n", i18n.T(lang, "hub-kb.person_confirmed_facts"), p.Pinned)
	}
	if p.Note != "" {
		fmt.Fprintf(&b, "%s\n\n", p.Note)
	}
	if style := SanitizeCommunicationStyle(p.CommunicationStyle); style != "" {
		fmt.Fprintf(&b, "沟通风格：%s\n\n", style) // i18n-ignore: summary.md is read by the model
	}
	b.WriteString(profilesMarkdown(profiles)) // the writers' profiles, each part under its own heading (profile.go)
	if p.Importance != "" {
		b.WriteString(i18n.T(lang, "hub-kb.person_relevance", i18n.Args{
			"importance": p.Importance, "owner": owner, "relevance": p.Relevance, "tags": strings.Join(p.Tags, " "),
		}))
		b.WriteString("\n\n")
	}
	if len(p.Projects) > 0 {
		b.WriteString(i18n.T(lang, "hub-kb.person_projects"))
		b.WriteString("\n")
		for _, slug := range p.Projects {
			if pr, ok := e.Store.Project(slug); ok {
				// Keep progress on the project so each compression does not rewrite every member's summary.
				fmt.Fprintf(&b, "- %s（projects/%s）\n", pr.Name, pr.Slug)
			}
		}
		b.WriteString("\n")
	}
	chats, totalChats := e.personSummaryChats(p)
	if totalChats > 0 {
		b.WriteString(i18n.T(lang, "hub-kb.person_chats"))
		b.WriteString("\n")
		shown, usedBytes := 0, 0
		listed := make(map[string]bool, len(chats))
		for _, c := range chats {
			if shown >= personChatListLimit {
				break
			}
			oneLine := c.OneLine
			if c.Kind == "group" || c.Kind == "pr" || c.Kind == "issue" {
				// Group progress and PR/issue review threads are high-churn and high-noise: keep their current
				// state on the chat itself so listing them here does not rewrite every participant's summary
				// or flood the 14 KB cap on automated review accounts (#51528).
				oneLine = ""
			}
			line := fmt.Sprintf("- %s（chats/%s，%s）%s\n", clip(c.Name, personChatNameMaxRunes), c.ID, c.Kind, prefixed(" — ", oneLine))
			// Keep the whole chat list well below the 14 KB summary cap even when names/one-lines are long.
			if shown > 0 && usedBytes+len(line) > personChatsSectionMaxBytes {
				break
			}
			b.WriteString(line)
			usedBytes += len(line)
			shown++
			listed[c.ID] = true
		}
		// Older managers redact private chats from the rendered refs alone (their retention recheck passes no
		// raw metadata, and only kind "group" is exempt). Keep a compact ref for capped-out dm/mail unconditionally
		// (the private-chat section only renders those, and their count per person is small). Groups get a compact
		// ref only once they are sensitive or archived; chat classification rewrites linked person summaries, so a
		// later classification still adds the ref. Ordinary groups stay capped to protect the 14 KB bound (#51528).
		compact := 0
		for _, c := range chats {
			if listed[c.ID] {
				continue
			}
			switch c.Kind {
			case "dm", "mail":
			case "group":
				if len(c.SensitiveCategories) == 0 && !e.ArchiveHidden(KindChat, c.ID) {
					continue
				}
			default:
				continue
			}
			fmt.Fprintf(&b, "- （chats/%s，%s）\n", c.ID, c.Kind)
			listed[c.ID] = true
			compact++
		}
		if omitted := totalChats - shown - compact; omitted > 0 {
			fmt.Fprintf(&b, "%s\n", i18n.T(lang, "hub-kb.person_chats_omitted", i18n.Args{"count": omitted}))
		}
		b.WriteString("\n")
	}
	for _, cid := range p.Chats {
		if c, ok := e.Store.Chat(cid); ok && (c.Kind == "dm" || c.Kind == "mail") {
			if sum := strings.TrimSpace(e.Store.Summary(KindChat, cid)); sum != "" {
				fmt.Fprintf(&b, "%s\n%s\n", i18n.T(lang, "hub-kb.person_private_chats", i18n.Args{"owner": owner}), strings.TrimPrefix(sum, "# "+c.Name+"\n\n"))
			}
		}
	}
	return b.String()
}

// personChatNameMaxRunes bounds a chat name in the person summary's chat list; source names can be long PR titles.
const personChatNameMaxRunes = 80

// personChatListLimit caps how many chats the person summary lists. A review bot can accumulate hundreds of PR/issue
// sessions; rendering every one oldest-first pushed the latest sessions and the private-chat section past the 14 KB
// summary cap (#51528).
const personChatListLimit = 30

// personChatsSectionMaxBytes caps the rendered chat-list section itself, so even long names or one-lines cannot crowd
// the private-chat section out of the 14 KB summary.
const personChatsSectionMaxBytes = 3072

// personSummaryChats returns every existing chat sorted for the summary list: private/group conversations first,
// newest activity first, with high-noise pr/issue threads last. The rich bullets are capped by the caller; dm/mail/group
// chats beyond the cap still get compact refs for redaction compatibility. The second value is how many of p.Chats
// exist in the store. The selection is deterministic so repeated renders do not churn the summary.
func (e *Engine) personSummaryChats(p *Person) ([]*Chat, int) {
	type ranked struct {
		c    *Chat
		at   time.Time
		rank int
	}
	all := make([]ranked, 0, len(p.Chats))
	for _, cid := range p.Chats {
		c, ok := e.Store.Chat(cid)
		if !ok {
			continue
		}
		at := c.LastAt
		if at.IsZero() {
			at = c.Created
		}
		all = append(all, ranked{c: c, at: at, rank: personChatRank(c.Kind)})
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].rank != all[j].rank {
			return all[i].rank < all[j].rank
		}
		if !all[i].at.Equal(all[j].at) {
			return all[i].at.After(all[j].at)
		}
		return all[i].c.ID < all[j].c.ID
	})
	total := len(all)
	out := make([]*Chat, len(all))
	for i, r := range all {
		out[i] = r.c
	}
	return out, total
}

// personChatRank orders chat kinds for the summary list: private and group conversations first, then other sessions,
// with pr/issue review threads last because they are the high-noise bulk on automated accounts.
func personChatRank(kind string) int {
	switch kind {
	case "dm", "mail":
		return 0
	case "group", "channel", "bot":
		return 1
	case "pr", "issue":
		return 3
	default:
		return 2
	}
}

func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}
