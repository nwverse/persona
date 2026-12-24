package convpins

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestValidateSupervisorTarget(t *testing.T) {
	errUnavail := errors.New("directions unavailable")

	if err := ValidateSupervisorTarget("space-lead", true, false, false, false, false, false, errUnavail); err != nil {
		t.Fatalf("space supervisor rejected: %v", err)
	}
	if err := ValidateSupervisorTarget("lead-1", false, true, true, true, false, false, errUnavail); err != nil {
		t.Fatalf("conversation-backed direction lead rejected: %v", err)
	}
	if err := ValidateSupervisorTarget("lead-1", false, true, false, false, false, false, errUnavail); !errors.Is(err, errUnavail) {
		t.Fatalf("unloaded direction lead = %v, want %v", err, errUnavail)
	}
	if err := ValidateSupervisorTarget("outside-1", false, true, true, true, true, false, errUnavail); err == nil {
		t.Fatal("outside reporting leader must be rejected")
	}
	if err := ValidateSupervisorTarget("outside-2", false, false, true, true, true, true, errUnavail); err == nil {
		t.Fatal("outside reporting direction must be rejected even if side flag were true")
	}
	if err := ValidateSupervisorTarget("side-1", false, false, false, true, false, true, errUnavail); err != nil {
		t.Fatalf("eligible non-main assistant conversation rejected: %v", err)
	}
	if err := ValidateSupervisorTarget("gone-1", false, false, false, true, false, false, errUnavail); err == nil || !strings.Contains(err.Error(), "not an active supervisor") {
		t.Fatalf("ineligible conversation = %v, want clear refusal", err)
	}
}

func TestTransferAndProgressPredicates(t *testing.T) {
	if !CanTransferTasks(true, false, false) || !CanTransferTasks(false, true, false) || !CanTransferTasks(false, false, true) {
		t.Fatal("main, leader, and eligible ordinary conversation must be allowed to call agent_transfer")
	}
	if CanTransferTasks(false, false, false) {
		t.Fatal("ineligible caller must be refused agent_transfer")
	}
	if got := TransferRefusalWho(true, false, false); !strings.Contains(got, "only the main conversation or the owner") {
		t.Fatalf("main refusal clause = %q", got)
	}
	if got := TransferRefusalWho(false, false, true); !strings.Contains(got, "only that supervisor, the main conversation, or the owner") {
		t.Fatalf("eligible side refusal clause = %q", got)
	}
	ctx := context.Background()
	never := func(context.Context, string) bool { return false }
	always := func(context.Context, string) bool { return true }
	if CanReportProgress(ctx, "", always, always) {
		t.Fatal("empty caller cannot report progress")
	}
	if !CanReportProgress(ctx, "lead-1", always, never) || !CanReportProgress(ctx, "side-1", never, always) {
		t.Fatal("leader and eligible non-main conversation must be allowed to report progress")
	}
	if CanReportProgress(ctx, "main", never, never) {
		t.Fatal("main or ineligible caller must not report progress")
	}
}

func TestConversationDirectionCreationAndNotesRules(t *testing.T) {
	if CanCreateConversationDirection("", false, true, true) {
		t.Fatal("blank id must not create direction")
	}
	if !CanCreateConversationDirection("side-1", false, false, true) {
		t.Fatal("eligible ordinary conversation must lazily materialize direction on app route")
	}
	if CanCreateConversationDirection("side-1", true, false, true) {
		t.Fatal("requireCurrent mode must still require active leader")
	}
	if CanCreateConversationDirection("gone-1", false, false, false) {
		t.Fatal("unknown/archived conversation must not materialize direction")
	}

	if !ShouldApplyConversationNotes(true, true, false, false, false, true) {
		t.Fatal("active leader with notes must apply notes")
	}
	if !ShouldApplyConversationNotes(false, true, true, false, false, true) {
		t.Fatal("ordinary conversation with conversation-only notes record must apply notes")
	}
	if ShouldApplyConversationNotes(false, true, false, false, false, true) {
		t.Fatal("legacy former leader removed from Leaders must not apply notes")
	}
	if ShouldApplyConversationNotes(false, true, true, true, false, true) || ShouldApplyConversationNotes(true, true, false, false, true, true) {
		t.Fatal("ended or outside direction must not apply notes")
	}
}

func TestDeleteProtectionKeyAndHasPin(t *testing.T) {
	pins := []assistantwire.ConversationPin{{ConversationID: wireids.ConversationID("pin-1"), MachineID: wireids.MachineID("mac")}}
	if !HasPin(pins, "pin-1") || HasPin(pins, "other") || HasPin(pins, "") {
		t.Fatal("HasPin mismatch")
	}
	if got := DeleteProtectionKey(true, true, true); got != "assistant-conversation_delete.protected" {
		t.Fatalf("main/bg key = %q", got)
	}
	if got := DeleteProtectionKey(false, true, true); got != "assistant-conversation_delete.lead_protected" {
		t.Fatalf("leader key = %q", got)
	}
	if got := DeleteProtectionKey(false, false, true); got != "assistant-conversation_delete.pinned_protected" {
		t.Fatalf("pinned key = %q", got)
	}
	if got := DeleteProtectionKey(false, false, false); got != "" {
		t.Fatalf("unpinned ordinary key = %q, want empty", got)
	}
}
