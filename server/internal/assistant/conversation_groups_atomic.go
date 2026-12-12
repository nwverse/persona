package assistant

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A group edit guards both rows with their durable revisions, including when another manager owns the winning write.
// PutSettings alone does not give a manager this capability.
type conversationGroupRevisionStore interface {
	Store
	SettingWithRevision(context.Context, string, any) (int64, bool, error)
	CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
}

var errConversationGroupStorage = errors.New("conversation group writes require a revision-capable manager store")

func conversationGroupsConditional(st Store) bool {
	_, ok := st.(conversationGroupRevisionStore)
	return ok
}

// These values are decoded for this edit alone. No pointer in them belongs to a Service cache until a successful save.
type conversationGroupState struct {
	store        conversationGroupRevisionStore
	settings     Settings
	settingsRev  int64
	tags         map[string]*conversationTags
	tagsRev      int64
	deletionsRev *int64 // only operations targeting a live conversation guard this ledger
}

func readConversationGroupState(ctx context.Context, rs conversationGroupRevisionStore) (conversationGroupState, error) {
	state := conversationGroupState{store: rs}
	var err error
	// Group proposals use only the JSON profile. Its row revision does not cover the separate attention digest.
	state.settingsRev, _, err = rs.SettingWithRevision(ctx, settingsKey, &state.settings)
	if err != nil {
		return state, err
	}
	state.tagsRev, _, err = rs.SettingWithRevision(ctx, conversationTagsKey, &state.tags)
	if state.tags == nil {
		state.tags = map[string]*conversationTags{}
	}
	return state, err
}

func (state *conversationGroupState) groups() []assistantwire.ConversationGroup {
	return convtags.Groups(state.settings.ConversationGroups, state.settings.ConversationTagFilters)
}

// Resolve routing from the same profile the write guards. A rejected request must not refresh either profile or tag cache.
func (state *conversationGroupState) target(ctx context.Context, s *Service, machine, id string) (string, error) {
	if machine == "" {
		machine = s.directionMachine(ctx, s.effective(ctx, state.settings), id)
	}
	if machine == "" || !validSessionID(id) {
		return "", errors.New("invalid conversation id")
	}
	if err := s.conversationAvailable(ctx, machine, id); err != nil {
		return "", err
	}
	var rows map[string]deletedConversation
	rev, _, err := state.store.SettingWithRevision(ctx, deletedConversationsKey, &rows)
	if err != nil {
		return "", err
	}
	for _, alias := range s.physicalAliases(machine) {
		if _, deleted := lookupRuntimeListID(rows, alias, id); deleted {
			return "", s.conversationDeletedError(ctx)
		}
	}
	state.deletionsRev = &rev
	return machine, nil
}

// apply commits before touching either cache. The caller holds prefs.change then tags.mu. Ordinary tag writes and
// deletion cleanup guard the profile but do not write it. A nil tags map means check the revisions without writing.
func (state *conversationGroupState) apply(ctx context.Context, s *Service, profile *Settings, tags map[string]*conversationTags) error {
	expected := map[string]int64{settingsKey: state.settingsRev, conversationTagsKey: state.tagsRev}
	if state.deletionsRev != nil {
		expected[deletedConversationsKey] = *state.deletionsRev
	}
	values := make(map[string]any, 2)
	if tags != nil {
		values[conversationTagsKey] = tags
	}
	if profile != nil {
		values[settingsKey] = profile
	}
	_, saved, err := state.store.CompareSettingsRevisions(ctx, expected, values)
	if err != nil {
		return err
	}
	if !saved {
		return convtags.ErrGroupsChanged
	}
	if tags != nil {
		s.tags.m, s.tags.loaded = tags, true
	}
	if profile != nil {
		// The CAS committed the JSON, not the independently writable digest. Read the override from this same
		// store after commit; use only the digest, never mix another group revision into the committed pair.
		at := time.Now()
		if st, ok := state.store.(attentionPreferenceStore); ok {
			var ignore struct{}
			profile.attentionDigest, err = st.SettingsWithAttentionDigest(ctx, settingsKey, &ignore)
			if err != nil {
				at = time.Time{} // keep a last-good copy, but the next fresh reader must try the store
			}
		}
		b := &s.prefs
		b.mu.Lock()
		if at.IsZero() && b.cached != nil {
			profile.attentionDigest = b.cached.attentionDigest
		}
		b.cached, b.at = profile, at
		b.gen++
		b.mu.Unlock()
	}
	return nil
}

func (s *Service) conversationGroupsChanged(ctx context.Context) {
	s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{
		Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(s.managerIdentity()),
	})
	s.settingsChanged(ctx)
}

// Lock only to commit and install the caches. Reads (including machine resolution) need no process lock: the CAS
// checks their revisions on this process as well as across processes. Publication may take these locks again.
func (state *conversationGroupState) saveGroup(ctx context.Context, s *Service) (bool, error) {
	s.prefs.change.Lock()
	s.tags.mu.Lock()
	err := state.apply(ctx, s, &state.settings, state.tags)
	s.tags.mu.Unlock()
	s.prefs.change.Unlock()
	if err != nil {
		return false, err
	}
	s.conversationGroupsChanged(ctx)
	return true, nil
}

func (h tagsHost) read(ctx context.Context) (conversationGroupState, error) {
	rs, ok := h.s.store().(conversationGroupRevisionStore)
	if !ok {
		return conversationGroupState{}, errConversationGroupStorage
	}
	return readConversationGroupState(ctx, rs)
}

func (h tagsHost) ReplaceGroups(ctx context.Context, expected, next []assistantwire.ConversationGroup) (bool, error) {
	state, err := h.read(ctx)
	if err != nil {
		return false, err
	}
	if expected == nil || next == nil || !slices.Equal(state.groups(), expected) {
		return false, convtags.ErrGroupsChanged
	}
	// Saving an explicit [] disables projection from filters; it is different from an absent saved list.
	if state.settings.ConversationGroups != nil && slices.Equal(state.settings.ConversationGroups, next) {
		return false, nil
	}
	state.settings.ConversationGroups = slices.Clone(next)
	return state.saveGroup(ctx, h.s)
}

func (h tagsHost) MoveConversationToGroup(ctx context.Context, id, group, color string, expected []assistantwire.ConversationGroup) (bool, error) {
	state, err := h.read(ctx)
	if err != nil {
		return false, err
	}
	machine, err := state.target(ctx, h.s, "", id)
	if err != nil {
		return false, err
	}
	groups := state.groups()
	if expected == nil || !slices.Equal(groups, expected) {
		return false, convtags.ErrGroupsChanged
	}
	before := recordTags(state.tags[id])
	next, err := convtags.Moved(before, groups, group)
	if err != nil {
		return false, err
	}
	if group != "" && !slices.ContainsFunc(groups, func(g assistantwire.ConversationGroup) bool { return g.Tag == group }) {
		state.settings.ConversationGroups, err = convtags.NormalizeGroups(append(slices.Clone(groups), assistantwire.ConversationGroup{Tag: group, Color: color}))
		if err != nil {
			return false, err
		}
	} else if slices.Equal(before, next) {
		return false, nil
	}
	putConversationTags(state.tags, machine, id, next, titleByUser)
	return state.saveGroup(ctx, h.s)
}

func (h tagsHost) RenameGroup(ctx context.Context, from, to string, expected []assistantwire.ConversationGroup) (bool, error) {
	if _, err := convtags.NormalizeGroups([]assistantwire.ConversationGroup{{Tag: to}}); err != nil {
		return false, err
	}
	state, err := h.read(ctx)
	if err != nil {
		return false, err
	}
	groups := state.groups()
	if expected == nil || !slices.Equal(groups, expected) {
		return false, convtags.ErrGroupsChanged
	}
	i := slices.IndexFunc(groups, func(g assistantwire.ConversationGroup) bool { return g.Tag == from })
	if i < 0 {
		return false, convtags.ErrNoGroup
	}
	if from == to {
		return false, nil
	}
	if slices.ContainsFunc(groups, func(g assistantwire.ConversationGroup) bool { return g.Tag == to }) {
		return false, convtags.ErrGroupExists
	}
	groups[i].Tag = to
	state.settings.ConversationGroups = groups
	if filters, changed := convtags.Renamed(state.settings.ConversationTagFilters, from, to); changed {
		state.settings.ConversationTagFilters = filters
	}
	for id, record := range state.tags {
		if tags, changed := convtags.Renamed(recordTags(record), from, to); changed {
			putConversationTags(state.tags, record.MachineID, id, tags, titleByUser)
		}
	}
	return state.saveGroup(ctx, h.s)
}

var _ convtags.Host = tagsHost{}
