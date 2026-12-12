package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type tagsHost struct {
	platform.Base
	s *Service
}

func (s *Service) tagEditor() convtags.Editor[Settings] {
	return convtags.NewEditor[Settings](tagsHost{s, s}, &s.prefs.change, &s.tags)
}

func (tagsHost) ValidConversationID(id string) bool { return validSessionID(id) }
func (tagsHost) GroupFields(v *Settings) (*[]assistantwire.ConversationGroup, *[]string) {
	return &v.ConversationGroups, &v.ConversationTagFilters
}
func (h tagsHost) LegacyGroups(ctx context.Context) []assistantwire.ConversationGroup {
	return h.s.settings(ctx).ConversationGroups
}

// Route from the same private profile the write guards, not an earlier cached route. Live targets guard the deletion
// ledger too, even when another manager is the first to insert it. Legacy tag-only edits have no revision store.
func (h tagsHost) TagTarget(ctx context.Context, st settings.RevisionStore, profile *Settings, machine, id string) (string, int64, error) {
	s := h.s
	if machine == "" {
		if profile == nil {
			machine = s.directionMachineNow(ctx, id)
		} else {
			machine = s.directionMachine(ctx, s.effective(ctx, *profile), id)
		}
	}
	if machine == "" || !validSessionID(id) {
		return "", 0, errors.New("invalid conversation id")
	}
	if err := s.conversationAvailable(ctx, machine, id); err != nil || st == nil {
		return machine, 0, err
	}
	var rows map[string]deletedConversation
	rev, _, err := st.SettingWithRevision(ctx, deletedConversationsKey, &rows)
	if err != nil {
		return "", 0, err
	}
	for _, alias := range s.physicalAliases(machine) {
		if _, deleted := lookupRuntimeListID(rows, alias, id); deleted {
			return "", 0, s.conversationDeletedError(ctx)
		}
	}
	return machine, rev, nil
}

// Only the JSON profile and tags committed together. Refresh just the independent digest, from that same store.
// A read outage after commit expires the cache, but must not report that the durable mutation failed.
func (h tagsHost) InstallGroupProfile(ctx context.Context, st settings.RevisionStore, profile *Settings) {
	digest, err := settings.ReadDigest(ctx, st)
	b := &h.s.prefs
	b.mu.Lock()
	defer b.mu.Unlock()
	at := time.Now()
	if err != nil {
		at = time.Time{}
		if b.cached != nil {
			digest = b.cached.attentionDigest
		}
	}
	profile.attentionDigest = digest
	b.cached, b.at = profile, at
	b.gen++
}

func (h tagsHost) GroupsChanged(ctx context.Context) {
	h.s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{
		Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(h.s.managerIdentity()),
	})
	h.s.settingsChanged(ctx)
}

func (s *Service) conversationTagsRecords() (convtags.Records, bool) {
	return s.tags.Records(context.Background(), s)
}

func (s *Service) setConversationTags(ctx context.Context, machine, id string, tags []string, by string) (bool, error) {
	return s.tagEditor().ReplaceTags(ctx, machine, id, tags, by, nil)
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
	changed, err := s.tagEditor().ReplaceTags(ctx, c.MachineID, c.SessionID, a.Tags, titleByAssistant, func(next []string, groups []assistantwire.ConversationGroup) error {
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
