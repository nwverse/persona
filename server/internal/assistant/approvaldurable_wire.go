package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's side of the durable prepared approvals (approval_durable.go, #21461): the narrow questions they ask the
// rest of the root, the parts of a restored card that are the fleet's (its pending card, the journal's entry), and the
// families whose code is the root's: the executors of a repository's binding and of one of the assistant's own
// settings, and a message send's whole family (its descriptor, which outbound_messages.go builds, and its executor).

// durableHistoryTimeout is historyTimeout now (tests shorten it): how long one read or write of a durable card's rows
// may take.
func (s *Service) durableHistoryTimeout() time.Duration { return historyTimeout }

// durableWaitingWindow is approvalWaitingWindow now (tests shorten it): how long a prepared card waits for its answer
// once the call that asked stopped waiting.
func (s *Service) durableWaitingWindow() time.Duration { return approvalWaitingWindow }

// executeDurableExternalSources executes the external sources' family (internal/assistant/externalsources).
func (s *Service) executeDurableExternalSources(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	return s.externalSources().ExecuteDurable(ctx, d, r)
}

// livePreparedCreatedAt is when the card id, which this manager holds with a durable prepared approval, was created;
// false when it holds no such card.
func (s *Service) livePreparedCreatedAt(id string) (time.Time, bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	if p == nil || p.prepared == nil || p.prepared.durable == nil {
		return time.Time{}, false
	}
	return p.ix.CreatedAt, true
}

// durableRestoresItself says whether card ix comes back after a restart through code of its own rather than as a
// durable prepared approval: an outbound settings card (outbound_settings_approval.go) or an owner action proposal
// (owner_action_cards.go).
func (s *Service) durableRestoresItself(ix proto.Interaction) bool {
	return outboundSettingsCard(ix) || ownerActionProposal(ix)
}

// hasApprovalJournal says whether card ix has an approval journal entry.
func (s *Service) hasApprovalJournal(ctx context.Context, ix proto.Interaction) (bool, error) {
	_, found, err := s.approvalJournalRecord(ctx, ix)
	return found, err
}

// finishDurableJournal ends the journal entry of durable card ix, which ended without its answer being executed
// (approvalJournalFinished).
func (s *Service) finishDurableJournal(ctx context.Context, ix proto.Interaction, status, text string, finalized bool) {
	s.approvalJournalFinished(ctx, ix, status, text, finalized)
}

// updatePreparedApprovalExpiry moves the deadline of pending card p's durable prepared approval, in its stored row
// (savePreparedApprovalExpiry) and then in the card. It does nothing for a card without one.
func (s *Service) updatePreparedApprovalExpiry(ctx context.Context, p *pending, deadline time.Time) error {
	s.fleet.mu.Lock()
	if p == nil || p.prepared == nil || p.prepared.durable == nil {
		s.fleet.mu.Unlock()
		return nil
	}
	d := *p.prepared.durable
	ix := p.ix
	s.fleet.mu.Unlock()

	updated, err := s.savePreparedApprovalExpiry(ctx, ix, d, deadline)
	if updated == nil || err != nil {
		return err
	}
	s.fleet.mu.Lock()
	if p.prepared != nil && p.prepared.durable != nil {
		p.prepared.durable = updated
	}
	s.fleet.mu.Unlock()
	return nil
}

func (s *Service) ownsDurableWaiting(entry approvalJournalEntry) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[entry.ID]
	return p != nil && p.prepared != nil && p.prepared.durable != nil && p.prepared.waiting && entry.matchesStored(p.ix)
}

// retainDurableWaiting says whether the journal's waiting durable card entry is still to be kept after a restart
// (retainStoredDurable).
func (s *Service) retainDurableWaiting(ctx context.Context, entry approvalJournalEntry) (bool, error) {
	return s.retainStoredDurable(ctx, entry.ID, entry.CreatedAt, func() bool { return s.ownsDurableWaiting(entry) })
}

// prepareRestoredDurableLocked rehydrates a pending durable prepared card under s.fleet.mu (restoreDurableLocked
// decides): the card p gets the operation that executes the owner's answer and its deadline, and waits for the answer
// again. It returns (keep, promotePreDetachDeadline, needsCleanup).
func (s *Service) prepareRestoredDurableLocked(p *pending, stored proto.Interaction, snap durableRestoreSnapshot) (bool, time.Time, string) {
	return s.restoreDurableLocked(stored, snap, func(op approvalops.Operation, deadline time.Time) {
		runCtx := s.runCtx()
		p.ix.CanClarify = true
		p.ix.ExpiresAt = deadline
		p.ix.Private = p.ix.Private || op.Durable.Private()
		a := &preparedApproval{
			op:               op,
			durable:          op.Durable,
			caller:           runCtx,
			release:          make(chan struct{}),
			deliveries:       map[string]clarifyDelivery{},
			clarified:        true,
			waiting:          true,
			decisionDeadline: deadline,
		}
		close(a.release)
		p.prepared = a
		a.decisionTimer = time.AfterFunc(max(0, time.Until(deadline)), func() {
			if runCtx.Err() == nil {
				s.expirePreparedGen(p, 0)
			}
		})
		s.armPreparedStaleTimerLocked(p)
	})
}

// buildAssistantSettingDurable is assistantSettingDurable under the name settings_tool.go calls it by.
func (s *Service) buildAssistantSettingDurable(call ToolCall, toolName, action, key string, value json.RawMessage, lang i18n.Lang, proposal, expectedDigest string, sensitive, applyChecksProposal bool, card proto.Interaction, replacement, denied, unanswered string) *approvalops.Durable {
	return assistantSettingDurable(call, toolName, action, key, value, lang, proposal, expectedDigest, sensitive, applyChecksProposal, card, replacement, denied, unanswered)
}

// applyDurableOwnSetting applies a durable persona_settings card's change to one of the assistant's own settings (key)
// once the owner allowed it: only from where such a change may be asked (call), and only while the change still reads
// as the card proposed it (proposal, worded in lang, else in the owner's language) with the same effect
// (expectedDigest); approvalops.ErrStale when it no longer does.
func (s *Service) applyDurableOwnSetting(ctx context.Context, call ToolCall, action, key string, value json.RawMessage, lang, proposal, expectedDigest string) (string, error) {
	if err := s.checkPersonaSettingLocation(ctx, call, personaSettingsInput{Action: action, Key: key, Value: value}); err != nil {
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	o, found, err := s.lookupManagedOwnSetting(ctx, key)
	if err != nil {
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	if !found {
		return "", approvalops.ErrStale
	}
	fresh, err := s.prepareOwnSettingAction(ctx, o, action, value)
	if err != nil {
		return "", fmt.Errorf("%w: validate the approved operation against current state: %v", approvalops.ErrNotApplied, err)
	}
	if fresh == nil || fresh.apply == nil {
		return "", approvalops.ErrStale
	}
	l := i18n.Lang(lang)
	if l == "" {
		l = s.lang(ctx)
	}
	freshProposal := fresh.card(l)
	if freshProposal != proposal || fresh.effectiveDigest(o.Key, action, freshProposal) != expectedDigest {
		return "", approvalops.ErrStale
	}
	return fresh.apply(ctx)
}

type repositoryAddDurableMeta struct {
	Binding RepositoryBinding `json:"binding"`
}

func buildRepositoryAddDurable(
	machine, session, tool string,
	in repositorySaveRequest,
	binding RepositoryBinding,
	card proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	rawArgs, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	d, err := approvalops.NewDurable(approvalops.FamilyRepositoryAdd, tool, rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(repositoryAddDurableMeta{Binding: binding})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(machine, session).
		WithPolicy(card.DecisionClass, card.Private, false).
		WithOccurrence(card.ID, card.CreatedAt, card.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (s *Service) executeDurableRepositoryAdd(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	var meta repositoryAddDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil {
		return "", fmt.Errorf("%w: invalid repository durable metadata: %v", approvalops.ErrNotApplied, err)
	}
	saved, err := s.saveRepository(ctx, "", meta.Binding)
	if errors.Is(err, repositoryProblem("duplicate")) {
		return "", approvalops.ErrStale
	}
	if err != nil {
		return "", s.repositoryToolError(ctx, err)
	}
	out, err := json.Marshal(struct {
		repositoryBindingView
		RepoID repository.RepositoryID `json:"repo_id"`
	}{saved.view(), repository.RepositoryID(saved.ID)})
	return string(out), err
}

type messageSendInput struct {
	Channel        string                 `json:"channel"`
	Target         string                 `json:"target"`
	Text           string                 `json:"text"`
	Mentions       []outboundtext.Mention `json:"mentions,omitempty"`
	ReplyTo        string                 `json:"reply_to,omitempty"`
	ReplyInThread  bool                   `json:"reply_in_thread,omitempty"`
	SourceAccount  string                 `json:"source_account,omitempty"`
	Key            string                 `json:"idempotency_key"`
	MsgType        string                 `json:"msg_type,omitempty"`
	SingleAsk      string                 `json:"single_ask,omitempty"`
	SourceFacts    []string               `json:"source_facts,omitempty"`
	PriorThreadRef string                 `json:"prior_thread_ref,omitempty"`
	AllowLong      bool                   `json:"allow_long,omitempty"`
}

type messageSendDurableMeta struct {
	SendID               string                              `json:"send_id"`
	Identity             string                              `json:"identity"`
	Scenario             string                              `json:"scenario"`
	PlainBotGroupRequest bool                                `json:"plain_bot_group_request,omitempty"`
	NeedsPrivacyReview   bool                                `json:"needs_privacy_review,omitempty"`
	PrepHasCapOutbound   bool                                `json:"prep_has_cap_outbound,omitempty"`
	PrepErr              bool                                `json:"prep_err,omitempty"`
	DefaultSender        proto.SenderKey                     `json:"default_sender,omitempty"`
	PrepOptions          []assistantwire.InboxOutboundOption `json:"prep_options,omitempty"`
	PrepCanonicalTargets []string                            `json:"prep_canonical_targets,omitempty"`
	LintReport           *proto.VoiceLintReport              `json:"lint_report,omitempty"`
	TelemetryLintReport  *proto.VoiceLintReport              `json:"telemetry_lint_report,omitempty"`
	DraftSHA256          string                              `json:"draft_sha256,omitempty"`
	SourceFacts          string                              `json:"source_facts,omitempty"`
}

func buildMessageSendDurable(
	machine, session string,
	in messageSendInput,
	meta messageSendDurableMeta,
	ix proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	rawArgs, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(meta)
	if err != nil {
		return nil
	}
	d = d.WithOrigin(machine, session).
		WithPolicy(ix.DecisionClass, ix.Private || meta.NeedsPrivacyReview, false).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithIdempotencyToken(meta.SendID+":"+ix.ID).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (s *Service) executeDurableMessageSend(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	var in messageSendInput
	if err := json.Unmarshal(d.CanonicalArgs(), &in); err != nil {
		return "", fmt.Errorf("%w: invalid durable message_send args: %v", approvalops.ErrNotApplied, err)
	}
	var meta messageSendDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.SendID == "" {
		return "", fmt.Errorf("%w: invalid durable message_send metadata", approvalops.ErrNotApplied)
	}
	prepared, err := outboundtext.Prepare(in.Text, in.Mentions)
	if err != nil {
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	return s.applyPreparedMessageSend(ctx, d.MachineID(), d.SessionID(), d.InteractionID(), in, meta, prepared, r, nil)
}

func (s *Service) discardDurableMessageSend(ctx context.Context, d approvalops.Durable, status string) {
	if status != "denied" {
		return
	}
	var in messageSendInput
	var meta messageSendDurableMeta
	if json.Unmarshal(d.CanonicalArgs(), &in) != nil || json.Unmarshal(d.Meta(), &meta) != nil {
		return
	}
	s.recordMessageSendDecline(ctx, d.MachineID(), d.SessionID(), d.InteractionID(), in, meta)
}

func (s *Service) recordMessageSendDecline(ctx context.Context, machine, session, cardID string, in messageSendInput, meta messageSendDurableMeta) {
	if !meta.PlainBotGroupRequest || meta.NeedsPrivacyReview {
		return
	}
	reset := map[string]bool{in.Target: true}
	for _, opt := range meta.PrepOptions {
		if opt.Connector == "larkcli" && validMessageChat(opt.DispatchTarget) && opt.DispatchTarget == in.Target {
			reset[opt.DispatchTarget] = true
		}
	}
	for target := range reset {
		s.ownerMessageSendDecided(ctx, machine, session, "larkcli", target, meta.Scenario, "bot", false, cardID)
	}
}

func (s *Service) applyPreparedMessageSend(
	applyCtx context.Context,
	machine, session, cardID string,
	in messageSendInput,
	meta messageSendDurableMeta,
	prepared outboundtext.Message,
	res proto.Resolution,
	recordFailure func(error),
) (string, error) {
	fail := func(err error) {
		if recordFailure != nil {
			recordFailure(err)
		}
	}
	if s.outboundSendBlocked(applyCtx, machine, session) {
		err := errors.New("this conversation cannot send outward messages")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	autonomousSend := !meta.NeedsPrivacyReview && proto.AutonomousAllowed(proto.Interaction{Kind: proto.IxPermission, ToolName: "message_send", Private: meta.NeedsPrivacyReview}, res, time.Now())
	if (!res.UserAllowed() && !autonomousSend) || (meta.NeedsPrivacyReview && res.Remembered) {
		err := errors.New("the owner did not approve: nothing was sent.")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	if err := outboundvoice.ValidateVoiceGateResolution(proto.Interaction{
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		EditableText: prepared.EditableText,
		LintReport:   meta.LintReport,
		DraftSHA256:  meta.DraftSHA256,
	}, res, meta.SourceFacts); err != nil {
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	var chosen *assistantwire.InboxOutboundOption
	if len(meta.PrepOptions) == 0 {
		if res.SelectedSender != "" {
			fail(errInvalidSenderSelection)
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errInvalidSenderSelection)
		}
	} else {
		selectedKey := res.SelectedSender
		if selectedKey == "" {
			selectedKey = meta.DefaultSender
		}
		for i := range meta.PrepOptions {
			if meta.PrepOptions[i].Key == selectedKey {
				chosen = &meta.PrepOptions[i]
				break
			}
		}
		if chosen == nil || chosen.Disabled {
			fail(errInvalidSenderSelection)
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errInvalidSenderSelection)
		}
	}
	freshCfg, freshErr := s.inboxConfigFresh(applyCtx)
	if freshErr != nil {
		err := i18n.Err("assistant-outbound.prepare_failed")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	excludedNow := outboundAnyAliasExcludedByChats(freshCfg.Visibility, in.Channel, in.Target, meta.PrepCanonicalTargets, meta.PrepOptions) ||
		outboundAnyOptionReportsDM(freshCfg.Visibility, in.Channel, meta.PrepOptions)
	if !excludedNow {
		if chosen != nil {
			excludedNow = outboundTargetExcludedByVisibility(freshCfg.Visibility, in.Channel, chosen.Connector, in.Target, chosen.DispatchTarget, chosen.ResolvedTarget, chosen.ChatScope)
		} else {
			excludedNow = outboundTargetExcludedByVisibility(freshCfg.Visibility, in.Channel, in.Channel, in.Target, in.Target, "", connectorwire.OutboundChatScopeUnknown)
		}
	}
	if excludedNow {
		err := i18n.Err("assistant-outbound.larkcli_chat_excluded")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}

	finalWireText := prepared.WireText
	finalEditableText := prepared.EditableText
	survivingMentions := outboundtext.PreparedMentions(prepared.Bindings)
	edited := false
	if res.EditedText != "" {
		if res.Remembered || !res.PlainAllowWithEditedText() {
			fail(errInvalidEditedAnswer)
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errInvalidEditedAnswer)
		}
		if chosen != nil && chosen.Connector != "larkcli" {
			if !utf8.ValidString(res.EditedText) {
				fail(outboundtext.ErrEditedUTF8)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, outboundtext.ErrEditedUTF8)
			}
			if strings.TrimSpace(res.EditedText) == "" {
				fail(outboundtext.ErrEditedEmpty)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, outboundtext.ErrEditedEmpty)
			}
			if len(res.EditedText) > outboundtext.MaxMessageBytes {
				fail(outboundtext.ErrEditedLimit)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, outboundtext.ErrEditedLimit)
			}
			finalEditableText = res.EditedText
			edited = finalEditableText != prepared.EditableText
			if edited {
				survivingMentions = outboundtext.SurvivingMentions(res.EditedText, prepared.Bindings)
			}
		} else {
			wire, changed, editErr := outboundtext.ApplyEdit(prepared, res.EditedText)
			if editErr != nil {
				fail(editErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, editErr)
			}
			finalWireText = wire
			finalEditableText = res.EditedText
			if res.EditedText != prepared.EditableText {
				survivingMentions = outboundtext.SurvivingMentions(res.EditedText, prepared.Bindings)
			}
			edited = changed
		}
	}

	approvalKind := "card"
	if autonomousSend {
		approvalKind = "autonomous"
	}
	a := outboundApproval{
		ID:         cardID,
		Kind:       approvalKind,
		Scenario:   meta.Scenario,
		Identity:   meta.Identity,
		Machine:    machine,
		Session:    session,
		LintReport: outboundvoice.TelemetryLintReport(meta.TelemetryLintReport, meta.LintReport),
	}
	if edited && res.EditReason.Valid() {
		a.EditReason = res.EditReason
	}
	var (
		already        bool
		sendErr        error
		actualChannel  = in.Channel
		actualTarget   = in.Target
		actualIdentity = meta.Identity
	)
	if len(meta.PrepOptions) == 0 {
		sendApproval := a
		if edited {
			sendApproval.EditedFrom = prepared.WireText
		}
		s.standingMu.Lock()
		sendCtx := context.WithValue(applyCtx, outboundApprovalKey{}, sendApproval)
		already, sendErr = s.connectorReply(sendCtx, in.Channel, connectorMessage(in.Target, finalWireText), meta.SendID)
		s.standingMu.Unlock()
	} else {
		if res.SelectedSender == "" {
			s.standingMu.Lock()
			curIdentity, idErr := s.outboundIdentity(applyCtx)
			s.standingMu.Unlock()
			if idErr != nil {
				if edited {
					idErr = wrapEditedExecutionError(idErr, finalEditableText)
				}
				fail(idErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, idErr)
			}
			if curIdentity != meta.Identity {
				staleErr := i18n.Err("assistant-outbound.scope_changed")
				if edited {
					staleErr = wrapEditedExecutionError(staleErr, finalEditableText)
				}
				fail(staleErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrStale, staleErr)
			}
		}
		sendReplyTo := ""
		sendReplyInThread := false
		if in.ReplyTo != "" {
			if outboundvoice.OptionSupportsNativeReply(*chosen, in.Target, in.ReplyTo) {
				sendReplyTo = in.ReplyTo
				sendReplyInThread = in.ReplyInThread
			} else if in.ReplyInThread {
				err := i18n.Err("assistant-outbound.larkcli_cross_channel_thread_unsupported")
				fail(err)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
			}
		}
		sendText := finalEditableText
		auditText := finalEditableText
		editedFrom := prepared.EditableText
		sendMentions := survivingMentions
		if chosen.Connector == "larkcli" {
			sendText = finalWireText
			auditText = finalWireText
			editedFrom = prepared.WireText
		}
		sendApproval := a
		sendApproval.Identity = string(chosen.Identity)
		sendApproval.SelectedSender = string(chosen.Key)
		sendApproval.ReplyTo = sendReplyTo
		sendApproval.ReplyInThread = sendReplyInThread
		if edited {
			sendApproval.EditedFrom = editedFrom
		}
		dispatchTarget := chosen.DispatchTarget
		if dispatchTarget == "" {
			dispatchTarget = in.Target
		}
		actualChannel = chosen.Connector
		actualTarget = dispatchTarget
		actualIdentity = string(chosen.Identity)
		already, sendErr = s.sendPreparedOutbound(applyCtx, chosen, in.Channel, dispatchTarget, sendText, auditText, meta.SendID, sendMentions, sendReplyTo, sendReplyInThread, sendApproval)
	}
	if sendErr != nil {
		if edited {
			sendErr = wrapEditedExecutionError(sendErr, finalEditableText)
		}
		fail(sendErr)
		if isOutboundScopeChanged(sendErr) {
			return "", fmt.Errorf("%w: %w", approvalops.ErrStale, sendErr)
		}
		if isOutboundPreTransportError(sendErr) {
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, sendErr)
		}
		return "", sendErr
	}
	if already {
		dupErr := i18n.Err("assistant-outbound.already_delivered")
		fail(dupErr)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, dupErr)
	}
	if res.UserAllowed() && meta.PlainBotGroupRequest && !meta.PrepErr && !meta.NeedsPrivacyReview && !edited && res.EditedText == "" &&
		actualChannel == "larkcli" && actualIdentity == "bot" && actualTarget == in.Target &&
		((!meta.PrepHasCapOutbound && chosen == nil) || (chosen != nil && chosen.ChatScope == connectorwire.OutboundChatScopeGroup)) {
		s.ownerMessageSendDecided(applyCtx, machine, session, actualChannel, actualTarget, meta.Scenario, actualIdentity, true, cardID)
	}
	if edited {
		out, _ := json.Marshal(struct {
			Sent   bool   `json:"sent"`
			Edited bool   `json:"edited"`
			Text   string `json:"text"`
		}{Sent: true, Edited: true, Text: res.EditedText})
		return string(out), nil
	}
	return `{"sent":true}`, nil
}

func messageSendReplacementScope(machine, session string, in messageSendInput) string {
	replacement := machine + "\x00" + session + "\x00message_send\x00" + in.Channel + "\x00" + in.Target + "\x00" + in.Key
	if in.ReplyTo != "" || in.ReplyInThread || in.SourceAccount != "" {
		replacement += "\x00" + in.ReplyTo + "\x00" + strconv.FormatBool(in.ReplyInThread) + "\x00" + in.SourceAccount
	}
	return replacement
}
