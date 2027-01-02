package approvaldurable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable/approvalstore"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/proto"
)

var ErrDecided = errors.New("card already decided or applying, cannot withdraw")

// OwnPreparedFamily excludes unrelated runtime permission cards. The family
// comes from the manager's prepared operation, never the caller's arguments.
func OwnPreparedFamily(row approvalstore.PreparedApprovalLifecycle) bool {
	switch row.Family {
	case approval.FamilyExtConnector, approval.FamilyExtSetting, approval.FamilyExtSubscription,
		approval.FamilyAssistantSetting, approval.FamilyExternalSources, approval.FamilyRepositoryAdd, approval.FamilyHubSetting:
		return row.ToolName != ""
	default:
		return MessageSendDurableRow(row)
	}
}

func (c *Component) validatePreparedOrigin(ctx context.Context, ix proto.Interaction, machine, session string, aliases func(string) []string) error {
	if strings.TrimSpace(machine) == "" || strings.TrimSpace(ix.MachineID) == "" || ix.SessionID == "" || ix.Kind != proto.IxPermission || ix.MirrorOf != "" {
		return NotOwnerError(ix.ID)
	}
	cm, cs, ok := c.ResolveCallerLogicalOrigin(ctx, machine, session, aliases)
	if !ok {
		return NotOwnerError(ix.ID)
	}
	om, os, ok := c.ResolveCardLogicalOrigin(ctx, ix.MachineID, ix.SessionID, "", "", aliases)
	if !ok || !SameLogicalOrigin(cm, cs, om, os, aliases) {
		return NotOwnerError(ix.ID)
	}
	return nil
}

func preparedWithdrawn(id string, already bool) string {
	raw, _ := json.Marshal(struct {
		ID         string `json:"interaction_id"`
		Withdrawn  bool   `json:"withdrawn"`
		Status     string `json:"status"`
		Idempotent bool   `json:"idempotent,omitempty"`
	}{id, true, WithdrawStatusWithdrawn, already})
	return string(raw)
}

// WithdrawOwnCard runs under the per-ID admission lock. A live claim and
// the durable compare-and-set must both succeed before reporting withdrawal.
func (c *Component) WithdrawOwnCard(ctx context.Context, id, machine, session, reason string, aliases func(string) []string, live *proto.Interaction, release func(), p ResolvePort, finalized func(proto.Interaction, proto.Resolution)) (string, error) {
	if strings.TrimSpace(machine) == "" || strings.TrimSpace(session) == "" || id == "" {
		return "", NotOwnerError(id)
	}
	row, found, err := c.GetLifecycle(ctx, id)
	if err != nil {
		return "", err
	}
	if found && !OwnPreparedFamily(row) {
		return "", NotOwnerError(id)
	}
	if found && MessageSendDurableRow(row) || !found && (live == nil || MessageSendOwnCard(*live)) {
		return c.WithdrawMessageSend(ctx, id, machine, session, reason, aliases, live, release, p, finalized)
	}
	var ix proto.Interaction
	if found {
		ix = proto.Interaction{ID: id, MachineID: row.MachineID, SessionID: row.SessionID, ToolName: row.ToolName, Kind: proto.IxPermission, CreatedAt: row.CreatedAt, ExpiresAt: row.ExpiresAt}
		if row.InteractionID != id || row.CreatedAt.IsZero() {
			return "", NotOwnerError(id)
		}
	} else {
		ix = *live
	}
	if err := c.validatePreparedOrigin(ctx, ix, machine, session, aliases); err != nil {
		return "", err
	}
	if found {
		switch row.State {
		case approvalstore.PreparedApprovalWithdrawn:
			return preparedWithdrawn(id, true), nil
		case approvalstore.PreparedApprovalPending:
		default:
			return "", ErrDecided
		}
		ctx = approvalstore.WithWithdrawalOccurrence(ctx, row)
	}
	if live != nil && !samePreparedCard(ix, *live, aliases) {
		return "", ErrDecided
	}
	for {
		hold := p.Cards().HoldOwnApproval(id)
		switch hold.Found() {
		case cardbook.WithdrawWait:
			select {
			case <-hold.Wait():
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		case cardbook.WithdrawHeld:
			if hold.Durable() != found || !samePreparedCard(ix, hold.Interaction(), aliases) {
				p.Cards().KeepAsked(hold)
				return "", ErrDecided
			}
			won, _, _, err := c.WithdrawLive(ctx, id, ix, found, reason, time.Now().UTC())
			if err != nil || !won {
				p.Cards().KeepAsked(hold)
				if err != nil {
					return "", err
				}
				return "", ErrDecided
			}
			card := p.Cards().WithdrawNow(hold, fmt.Sprintf("Approval %s withdrawn by its originating conversation. Nothing was applied.", id))
			if err := (ResolveFlow{}).Publish(p, card, "cancelled"); err != nil {
				return "", err
			}
			return preparedWithdrawn(id, false), nil
		case cardbook.WithdrawNone:
			if !found || live != nil {
				return "", ErrDecided
			}
			var d approval.Durable
			if json.Unmarshal(row.Envelope, &d) != nil || d.InteractionID() != id || d.Family() != row.Family || d.ToolName() != row.ToolName || d.MachineID() != row.MachineID || d.SessionID() != row.SessionID || !sameTimestampMicro(d.CreatedAt(), row.CreatedAt) {
				return "", ErrDecided
			}
			won, _, _, err := c.WithdrawCAS(ctx, id, reason, time.Now().UTC())
			if err != nil {
				return "", err
			}
			if !won {
				return "", ErrDecided
			}
			cleanup := context.WithoutCancel(ctx)
			if entry, ok := c.preparedExecutorFor(row.Family); ok && entry.discard != nil {
				entry.discard(cleanup, d, WithdrawStatusWithdrawn)
			}
			ix.CreatedAt, ix.DecisionClass, ix.Private = d.CreatedAt(), d.DecisionClass(), d.Private()
			if err := c.finalizeWithdrawnInteraction(cleanup, ix, &ix, c.abortJournal, finalized); err != nil {
				return "", err
			}
			return preparedWithdrawn(id, false), nil
		default:
			return "", ErrDecided
		}
	}
}

func samePreparedCard(a, b proto.Interaction, aliases func(string) []string) bool {
	return a.ID == b.ID && a.ToolName == b.ToolName && a.Kind == b.Kind && b.MirrorOf == "" && a.SessionID == b.SessionID && sameMachineAlias(a.MachineID, b.MachineID, aliases) && sameTimestampMicro(a.CreatedAt, b.CreatedAt)
}

func (c *Component) PendingConnectorIDs(ctx context.Context, machine, session string, aliases func(string) []string) []string {
	if machine == "" || session == "" || c.host == nil {
		return nil
	}
	st, ok := approvalstore.Resolve[interface {
		PendingConnectorIDs(context.Context, []string, string, int) ([]string, error)
	}](c.host.Store())
	if !ok {
		return nil
	}
	read, cancel := context.WithTimeout(ctx, c.historyTimeout())
	defer cancel()
	ids, err := st.PendingConnectorIDs(read, expandAliases(machine, aliases), session, pendingSummaryMaxItems)
	if err != nil {
		return nil
	}
	return ids
}
