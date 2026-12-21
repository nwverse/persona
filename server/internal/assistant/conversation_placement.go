package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	errPlacementInvalid = i18n.Err("assistant-conversations.placement_invalid")
	errPlacementRole    = i18n.Err("assistant-conversations.placement_role")
	errPlacementOrigin  = i18n.Err("assistant-conversations.placement_origin")
)

// isLarkOriginatedConversation reports whether an assistant conversation originated from Lark/Feishu
// (either a Lark /agent start or a non-main larkx/feishu channel conversation).
func isLarkOriginatedConversation(origin, originRef string) bool {
	return origin == OriginLarkAgent || (origin == OriginChannel && (originRef == "larkx" || originRef == channel.Feishu))
}

func normalizeAgentConversations(items []assistantwire.ConversationPlacement, main, background string) []assistantwire.ConversationPlacement {
	if len(items) == 0 {
		return nil
	}
	excluded := map[string]bool{main: true, background: true}
	var out []assistantwire.ConversationPlacement
	for _, it := range items {
		id := strings.TrimSpace(string(it.ConversationID))
		machine := strings.TrimSpace(string(it.MachineID))
		if excluded[id] || !validSessionID(id) || machine == "" {
			continue
		}
		excluded[id] = true
		out = append(out, assistantwire.ConversationPlacement{
			ConversationID: wireids.ConversationID(id),
			MachineID:      wireids.MachineID(machine),
		})
	}
	return out
}

func dropAgentConversation(items *[]assistantwire.ConversationPlacement, id string) bool {
	prev := *items
	match := func(it assistantwire.ConversationPlacement) bool { return string(it.ConversationID) == id }
	if !slices.ContainsFunc(prev, match) {
		return false
	}
	*items = slices.DeleteFunc(slices.Clone(prev), match)
	return true
}

func (v Settings) normalizedAgentConversations() []assistantwire.ConversationPlacement {
	return normalizeAgentConversations(v.AgentConversations, v.Main, v.BackgroundSupervisor)
}

func (s *Service) registerConversationPlacementRoutes() {
	s.handle(assistantwire.RouteConversationPlacement, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) || r.Header.Get(assistantwire.ExtensionHeader) != "" {
			apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
			return
		}
		id := strings.TrimSpace(r.PathValue("id"))
		if !validSessionID(id) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-conversation_delete.invalid"))
			return
		}
		if target := assistantwire.NamedManager(r); target != "" && target != s.managerIdentity() || r.URL.Query().Get("space") != "" {
			apierr.Write(w, http.StatusNotFound, convpins.ErrMissing)
			return
		}
		var in assistantwire.ConversationPlacementRequest
		dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, errPlacementInvalid)
			return
		}
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			apierr.Write(w, http.StatusBadRequest, errPlacementInvalid)
			return
		}
		placement := strings.TrimSpace(in.Placement)
		var listed bool
		switch placement {
		case assistantwire.ConversationPlacementAgents:
			listed = true
		case "", assistantwire.ConversationPlacementChats:
			placement = assistantwire.ConversationPlacementChats
			listed = false
		default:
			apierr.Write(w, http.StatusBadRequest, errPlacementInvalid)
			return
		}
		receipt, err := s.setConversationPlacement(r.Context(), id, listed)
		if err != nil {
			writeConversationPlacementError(w, err)
			return
		}
		receipt.Placement = placement
		apierr.WriteJSON(w, receipt)
	})
}

func writeConversationPlacementError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, convpins.ErrMissing):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, convpins.ErrDeleted):
		apierr.WriteCode(w, http.StatusGone, "conversation_deleted", err)
	case errors.Is(err, convpins.ErrArchived):
		apierr.WriteCode(w, http.StatusConflict, "conversation_archived", err)
	case errors.Is(err, errPlacementRole):
		apierr.WriteCode(w, http.StatusConflict, "conversation_role_conflict", err)
	case errors.Is(err, errPlacementOrigin):
		apierr.WriteCode(w, http.StatusConflict, "conversation_origin_ineligible", err)
	case errors.Is(err, settings.ErrProfileConflict):
		apierr.WriteCode(w, http.StatusConflict, "configuration_conflict", err)
	default:
		apierr.Write(w, http.StatusServiceUnavailable, convpins.ErrUnavailable)
	}
}

func (s *Service) setConversationPlacement(ctx context.Context, id string, listed bool) (receipt assistantwire.ConversationPlacementReceipt, err error) {
	receipt = assistantwire.ConversationPlacementReceipt{
		ConversationID: wireids.ConversationID(id),
		Placement:      assistantwire.ConversationPlacementChats,
		ListedInAgents: listed,
	}
	if listed {
		receipt.Placement = assistantwire.ConversationPlacementAgents
	}
	var touchedMachine string
	_, err = s.updateProfile(ctx, func(value *Settings, write settings.ProfileEdit) error {
		value.PinnedConversations = value.normalizedPins()
		value.AgentConversations = value.normalizedAgentConversations()

		var deleted map[string]struct {
			Hidden  bool   `json:"hidden_segment,omitempty"`
			Machine string `json:"machine_id"`
			ID      string `json:"session_id"`
		}
		if err := write.ReadGuarded(ctx, db.ConversationDeletionsKey, &deleted); err != nil {
			return err
		}
		isDeleted := func(machine string) bool {
			for _, row := range deleted {
				if !row.Hidden && row.ID == id && (machine == "" || s.sameMachine(row.Machine, machine)) {
					return true
				}
			}
			return false
		}

		if !listed {
			if isDeleted("") {
				return convpins.ErrDeleted
			}
			for _, existing := range value.AgentConversations {
				if string(existing.ConversationID) == id {
					touchedMachine = string(existing.MachineID)
					break
				}
			}
			receipt.Changed = dropAgentConversation(&value.AgentConversations, id)
			return nil
		}

		if id == value.Main || (value.BackgroundSupervisor != "" && id == value.BackgroundSupervisor) || slices.Contains(value.Leaders, id) {
			return errPlacementRole
		}

		var archives map[string]*struct{}
		if err := write.ReadGuarded(ctx, convpins.ArchiveKey, &archives); err != nil {
			return err
		}
		if archives[id] != nil {
			return convpins.ErrArchived
		}

		direction, _, loaded := s.directionSnapshot(ctx, id)
		if !loaded {
			return convpins.ErrUnavailable
		}
		if direction.Outside != nil {
			return errPlacementRole
		}
		logical, _, err := s.logicalHistory().ReadLogicalIndex(false)
		if err != nil {
			return convpins.ErrUnavailable
		}
		cfg := s.effective(ctx, *value)
		row, err := convpins.Target(id, cfg.MachineID, direction.MachineID, s.assistantMachines(ctx, cfg), logical, s.sameMachine, func(machine string) (proto.Session, bool) {
			if s.devs == nil {
				return s.session(ctx, machine, id)
			}
			session, ok := s.devs.Session(machine, id)
			host, known := s.fleetMachine(machine)
			if !ok || !known {
				return proto.Session{}, false
			}
			session.Assistant = host.isAssistant(session) || session.LogicalPlaceholder && session.Assistant
			return session, session.Assistant
		})
		if err != nil {
			return err
		}
		machine := s.canonical(row.MachineID)
		if isDeleted(machine) {
			return convpins.ErrDeleted
		}
		_, guest, guestErr := s.guestOf(ctx, machine, id)
		origin, ref, _, _, recorded, originErr := s.conversationOriginOf(ctx, machine, id)
		space, known := s.logicalHistory().ConversationRowSpace(ctx, row)
		if !known || originErr != nil || guestErr != nil {
			return convpins.ErrUnavailable
		}
		if !recorded {
			origin, ref = row.Origin, row.OriginRef
		}
		if guest || isMeetingRoomCwd(row.Cwd) || space != "" || !convpins.Eligible(row, s.managerIdentity(), origin, ref) {
			return errPlacementRole
		}
		if !isLarkOriginatedConversation(origin, ref) {
			return errPlacementOrigin
		}
		touchedMachine = machine
		entry := assistantwire.ConversationPlacement{
			ConversationID: wireids.ConversationID(id),
			MachineID:      wireids.MachineID(machine),
		}
		idx := slices.IndexFunc(value.AgentConversations, func(it assistantwire.ConversationPlacement) bool {
			return string(it.ConversationID) == id
		})
		changed := false
		if idx < 0 {
			value.AgentConversations = append(slices.Clone(value.AgentConversations), entry)
			changed = true
		} else if !s.sameMachine(string(value.AgentConversations[idx].MachineID), machine) {
			next := slices.Clone(value.AgentConversations)
			next[idx] = entry
			value.AgentConversations = next
			changed = true
		}
		if convpins.DropPin(&value.PinnedConversations, id) {
			changed = true
		}
		receipt.Changed = changed
		return nil
	}, profileEditOptions{changed: &receipt.Changed})
	if err == nil && receipt.Changed {
		cctx := context.WithoutCancel(ctx)
		s.publishSnapshot(cctx, false)
		if touchedMachine != "" {
			s.sessionsChanged(touchedMachine)
		}
	}
	return receipt, err
}

func (s *Service) cleanupAgentConversationPlacement(ctx context.Context, id string) error {
	placements := slices.Clone(s.settings(ctx).AgentConversations)
	if !dropAgentConversation(&placements, id) {
		return nil
	}
	_, err := s.setConversationPlacement(ctx, id, false)
	if errors.Is(err, convpins.ErrDeleted) {
		// Deletion cleanup still needs to remove stale placement entries after the tombstone is written.
		var changed bool
		_, err = s.updateProfile(ctx, func(value *Settings, _ settings.ProfileEdit) error {
			value.AgentConversations = value.normalizedAgentConversations()
			changed = dropAgentConversation(&value.AgentConversations, id)
			return nil
		}, profileEditOptions{changed: &changed})
		if err == nil && changed {
			s.publishSnapshot(context.WithoutCancel(ctx), false)
		}
	}
	return err
}
