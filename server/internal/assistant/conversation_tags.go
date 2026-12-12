package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// User-defined tags of assistant conversations (issue #9719): zero or more short labels per conversation, editable by
// both the user and the assistant. The book follows assistant.archived (conversations.go): the assistant owns the data
// in its settings store, keyed by conversation id, with the machine id and who changed it; the hub only forwards the
// routes. No database table or migration.
const conversationTagsKey = "assistant.conversation_tags"

// conversationTags is one conversation's current tag set and the provenance of its last change.
type conversationTags struct {
	MachineID string    `json:"machine_id"`
	Tags      []string  `json:"tags"`
	At        time.Time `json:"at"`
	By        string    `json:"by"` // user | assistant (titles.go's titleBy*)
}

type conversationTagsBook struct {
	mu     sync.Mutex
	loaded bool
	m      map[string]*conversationTags // by session id
}

// tagsLocked reads the book once; b.mu is held. A failed read leaves it unloaded (nothing is saved over it).
func (s *Service) tagsLocked(ctx context.Context) bool {
	b := &s.tags
	if b.loaded {
		return true
	}
	m := map[string]*conversationTags{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, conversationTagsKey, &m); err != nil {
			s.logf("load conversation tags: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]*conversationTags{}
	}
	b.m, b.loaded = m, true
	return true
}

func recordTags(rec *conversationTags) []string {
	if rec == nil {
		return nil
	}
	return rec.Tags
}

// conversationTagsSet returns the tags by conversation id (a copy of each list); false while the book could not be read.
func (s *Service) conversationTagsSet() (map[string][]string, bool) {
	records, ok := s.conversationTagsRecords()
	if !ok {
		return nil, false
	}
	out := make(map[string][]string, len(records))
	for id, rec := range records {
		if tags := recordTags(rec); len(tags) > 0 {
			out[id] = slices.Clone(tags)
		}
	}
	return out, true
}

// conversationTagsRecords snapshots the map under its lock; writers replace records rather than mutating them.
// A publisher may iterate this snapshot after unlocking, including while a later write adds or drops tags.
func (s *Service) conversationTagsRecords() (map[string]*conversationTags, bool) {
	b := &s.tags
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.tagsLocked(context.Background()) {
		return nil, false
	}
	return maps.Clone(b.m), true
}

// putConversationTags edits a private book, never the last published copy.
func putConversationTags(book map[string]*conversationTags, machine, id string, tags []string, by string) {
	if len(tags) == 0 {
		delete(book, id)
		return
	}
	book[id] = &conversationTags{MachineID: machine, Tags: slices.Clone(tags), At: time.Now().UTC(), By: by}
}

type tagConfirmation func(tags []string, groups []assistantwire.ConversationGroup) error

func (s *Service) setConversationTags(ctx context.Context, machine, id string, tags []string, by string) (bool, error) {
	return s.replaceConversationTags(ctx, machine, id, tags, by, nil)
}

// HTTP and MCP use the same proposal. A phone confirmation may wait arbitrarily long; hold no locks while waiting
// and never rebase the approved tags onto a new group or tag book. An HTTP caller omits machine to resolve it from
// the profile participating in the transaction.
func (s *Service) replaceConversationTags(ctx context.Context, machine, id string, tags []string, by string, confirm tagConfirmation) (bool, error) {
	if !validSessionID(id) {
		return false, errors.New("invalid conversation id")
	}
	normalized, err := convtags.NormalizeTags(tags)
	if err != nil {
		return false, err
	}
	st := s.store()
	if st == nil {
		return false, errors.New("no database")
	}
	rs, ok := st.(conversationGroupRevisionStore)
	if !ok {
		return s.replaceLegacyTags(ctx, st, machine, id, normalized, by, confirm)
	}
	state, err := readConversationGroupState(ctx, rs)
	if err != nil {
		return false, err
	}
	machine, err = state.target(ctx, s, machine, id)
	if err != nil {
		return false, err
	}
	groups, before := state.groups(), recordTags(state.tags[id])
	next := convtags.OneGroup(before, normalized, groups)
	if confirm != nil {
		if err := confirm(next, groups); err != nil {
			return false, err
		}
	}
	changed := !slices.Equal(before, next)
	var book map[string]*conversationTags
	if changed {
		book = state.tags
		putConversationTags(book, machine, id, next, by)
	} else if confirm == nil {
		return false, nil
	}
	// A confirmed no-op still checks its captured revisions: during the wait the user may have changed the tags.
	s.prefs.change.Lock()
	s.tags.mu.Lock()
	err = state.apply(ctx, s, nil, book)
	s.tags.mu.Unlock()
	s.prefs.change.Unlock()
	if err != nil {
		return false, err
	}
	if changed {
		s.publish(ctx)
	}
	return changed, nil
}

// Legacy stores have no cross-process CAS. Keep ordinary tag editing available, but recheck a confirmation against
// the current local groups and tags under the mutation locks. Group routes never fall back here.
func (s *Service) replaceLegacyTags(ctx context.Context, st Store, machine, id string, normalized []string, by string, confirm tagConfirmation) (bool, error) {
	if machine == "" {
		machine = s.directionMachineNow(ctx, id)
	}
	if machine == "" {
		return false, errors.New("invalid conversation id")
	}
	if err := s.conversationAvailable(ctx, machine, id); err != nil {
		return false, err
	}
	var approved []string
	if confirm != nil {
		book, ok := s.conversationTagsRecords()
		if !ok {
			return false, errors.New("conversation tags could not be read")
		}
		groups := s.settings(ctx).ConversationGroups
		approved = convtags.OneGroup(recordTags(book[id]), normalized, groups)
		if err := confirm(approved, groups); err != nil {
			return false, err
		}
	}
	changed, err := func() (bool, error) {
		s.prefs.change.Lock()
		defer s.prefs.change.Unlock()
		if err := s.conversationAvailable(ctx, machine, id); err != nil {
			return false, err
		}
		groups := s.settings(ctx).ConversationGroups
		b := &s.tags
		b.mu.Lock()
		defer b.mu.Unlock()
		if !s.tagsLocked(ctx) {
			return false, errors.New("conversation tags could not be read")
		}
		before := recordTags(b.m[id])
		next := convtags.OneGroup(before, normalized, groups)
		if confirm != nil && !slices.Equal(next, approved) {
			return false, convtags.ErrGroupsChanged
		}
		if slices.Equal(before, next) {
			return false, nil
		}
		book := maps.Clone(b.m)
		putConversationTags(book, machine, id, next, by)
		if err := st.PutSetting(ctx, conversationTagsKey, book); err != nil {
			return false, err
		}
		b.m = book
		return true, nil
	}()
	if changed {
		s.publish(ctx)
	}
	return changed, err
}

// The tombstone is already durable. Cleanup only removes the specified record from the current book; a retry of
// DELETE can finish a conflicted cleanup. The caller publishes once all cleanup steps have succeeded.
func (s *Service) dropConversationTags(ctx context.Context, id string) error {
	st := s.store()
	if st == nil {
		return errors.New("no database")
	}
	s.prefs.change.Lock()
	defer s.prefs.change.Unlock()
	s.tags.mu.Lock()
	defer s.tags.mu.Unlock()
	if rs, ok := st.(conversationGroupRevisionStore); ok {
		state, err := readConversationGroupState(ctx, rs)
		if err != nil {
			return err
		}
		if _, found := state.tags[id]; found {
			delete(state.tags, id)
			return state.apply(ctx, s, nil, state.tags)
		}
		s.tags.m, s.tags.loaded = state.tags, true
		return nil
	}
	var next map[string]*conversationTags
	if _, err := st.Setting(ctx, conversationTagsKey, &next); err != nil {
		return err
	}
	if _, found := next[id]; found {
		delete(next, id)
		if err := st.PutSetting(ctx, conversationTagsKey, next); err != nil {
			return err
		}
	}
	if next == nil {
		next = map[string]*conversationTags{}
	}
	s.tags.m, s.tags.loaded = next, true
	return nil
}

// tagsHost adapts the tag routes to the assistant. The three group mutations share the revisioned path exclusively.
type tagsHost struct{ s *Service }

func (tagsHost) ValidConversationID(id string) bool { return validSessionID(id) }

func (h tagsHost) SetConversationTags(ctx context.Context, id string, tags []string) (bool, error) {
	return h.s.setConversationTags(ctx, "", id, tags, titleByUser)
}

// toolConversationTagsSet is the conversation_tags_set MCP tool. It reaches accessible conversations across spaces
// (with cross-space mutations confirmed via privacy.Decide), replaces the whole tag set after normalization, and
// records the change as the assistant's.
func (s *Service) toolConversationTagsSet(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		ID   string   `json:"id"`
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	c, err := s.accessibleConversation(ctx, self, strings.TrimSpace(a.ID))
	if err != nil {
		return "", err
	}
	name := conversationName(c, s.settings(ctx).Main)
	var kept []string
	oneGroup := ""
	changed, err := s.replaceConversationTags(ctx, c.MachineID, c.SessionID, a.Tags, titleByAssistant, func(next []string, groups []assistantwire.ConversationGroup) error {
		kept = next
		// The card names the resolved conversation and shows only the exact tags that this write will save.
		proposal, err := json.Marshal(struct {
			ID   string   `json:"id"`
			Tags []string `json:"tags"`
		}{c.SessionID, next})
		if err != nil {
			return err
		}
		if list, err := convtags.NormalizeTags(a.Tags); err == nil && len(list) > len(next) {
			oneGroup = " A conversation is in one group at a time, so it keeps only the group it moves to: " + convtags.GroupOf(next, groups) + "."
		}
		return s.confirmCrossSpaceMutation(ctx, self, c, "conversation_tags_set", strings.Join(next, ", "), "tag "+name, proposal, "nothing changed")
	})
	if err != nil {
		return "", err
	}
	switch {
	case len(kept) == 0:
		if changed {
			// i18n-ignore: MCP tool output for the model; 「」 quotes conversation names like the neighboring conversation tools
			return fmt.Sprintf("Cleared every tag of 「%s」.", name), nil
		}
		// i18n-ignore: MCP tool output for the model; 「」 quotes conversation names like the neighboring conversation tools
		return fmt.Sprintf("「%s」 has no tags already.", name), nil
	case !changed:
		// i18n-ignore: MCP tool output for the model; 「」 quotes conversation names like the neighboring conversation tools
		return fmt.Sprintf("「%s」 already carries exactly these tags: %s.%s", name, strings.Join(kept, ", "), oneGroup), nil
	case c.SessionID == self:
		return fmt.Sprintf("Tagged this conversation with: %s.%s", strings.Join(kept, ", "), oneGroup), nil
	default:
		// i18n-ignore: MCP tool output for the model; 「」 quotes conversation names like the neighboring conversation tools
		return fmt.Sprintf("Set the tags of 「%s」 (%s) to: %s.%s", name, c.SessionID, strings.Join(kept, ", "), oneGroup), nil
	}
}
