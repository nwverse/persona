package cardpolicy_test

// Rapid independent-oracle property tests for approval_result.go,
// escalation_result.go, inbox_route.go and the push-source guard invariants
// (Refs #40625).

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolcaps"
	"pgregory.net/rapid"
)

func rapidString(rt *rapid.T, label string, max int) string {
	n := rapid.IntRange(0, max).Draw(rt, label+"_len")
	var b strings.Builder
	alphabet := []string{"a", "b", " ", "1", "-", "x", "\u00e9", "\u4e2d"}
	for i := 0; i < n; i++ {
		b.WriteString(alphabet[rapid.IntRange(0, len(alphabet)-1).Draw(rt, fmtLabel(label, i))])
	}
	return b.String()
}

func TestRapidApprovalResultTextAndStatusMappings(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	statuses := []string{"resolved", "approved", "covered", "denied", "expired", "replaced", "stale",
		"cancelled", "dismissed", "failed", "unknown", "", "other"}
	words := map[string]string{
		"resolved": "applied", "approved": "approved", "covered": "covered by a newer Always allow",
		"denied": "denied", "expired": "expired", "replaced": "replaced", "stale": "stale and cancelled",
		"cancelled": "cancelled", "dismissed": "dismissed", "failed": "left with an uncertain execution outcome",
	}
	checkResultText := func(hits map[string]int, id, status, summary, text string) {
		t.Helper()
		word := words[status]
		if word == "" {
			word = "finished"
		}
		var want string
		if summary != "" {
			want = fmt.Sprintf("Approval %s is %s and is no longer pending. Original request: %s. %s", id, word, summary, text)
		} else {
			want = fmt.Sprintf("Approval %s is %s and is no longer pending. %s", id, word, text)
		}
		got := cardpolicy.ApprovalResultTextWithSummary(id, status, summary, text)
		if got != want {
			t.Fatalf("ApprovalResultTextWithSummary(%q,%q,%q,%q) = %q, oracle %q", id, status, summary, text, got, want)
		}
		if plain := cardpolicy.ApprovalResultText(id, status, text); plain != cardpolicy.ApprovalResultTextWithSummary(id, status, "", text) {
			t.Fatalf("ApprovalResultText disagrees with WithSummary empty")
		}
		if got == want {
			if summary != "" {
				hits["has_summary"]++
			} else {
				hits["no_summary"]++
			}
			hits["status:"+status]++
		}
	}
	// Deterministic witnesses.
	for _, status := range statuses {
		checkResultText(witnessHits, "ix_1", status, "", "done")
		checkResultText(witnessHits, "ix_1", status, "Edit the config", "nothing ran")
	}
	if got, want := cardpolicy.QuestionInvalidationText("q1", "Roll out?"),
		"Question q1 was cancelled by a restart or upgrade and is no longer pending. Original question: Roll out?. Nothing was applied. Create a fresh ask_user card if you still need the user's answer."; got != want {
		t.Fatalf("QuestionInvalidationText = %q, want %q", got, want)
	}
	if got, want := cardpolicy.QuestionInvalidationText("q1", ""),
		"Question q1 was cancelled by a restart or upgrade and is no longer pending. Nothing was applied. Create a fresh ask_user card if you still need the user's answer."; got != want {
		t.Fatalf("QuestionInvalidationText empty = %q, want %q", got, want)
	}
	witnessHits["question_invalidation"]++
	if got := cardpolicy.ConsumedContinuationText("ix_c"); !strings.Contains(got, "Approval ix_c is no longer pending") ||
		!strings.Contains(got, "already consumed") {
		t.Fatalf("ConsumedContinuationText = %q", got)
	}
	witnessHits["consumed_continuation"]++
	if got := cardpolicy.OriginSendWakeText("ix_1", "another send"); !strings.Contains(got, "ix_1") || !strings.Contains(got, "ask_user_withdraw") {
		t.Fatalf("OriginSendWakeText = %q", got)
	}
	witnessHits["origin_send_wake"]++

	// RecoveredTerminalStatus oracle.
	checkRecovered := func(hits map[string]int, detachable bool, status string, res *proto.Resolution) {
		t.Helper()
		ix := proto.Interaction{Detachable: detachable}
		got := cardpolicy.RecoveredTerminalStatus(ix, status, res)
		want := status
		if status == "resolved" {
			want = "resolved"
			if res != nil {
				if res.Allow != nil {
					userAllowed := *res.Allow && res.AnsweredBy == "" && !res.Dismiss && !res.Cancel && !res.Late
					userDenied := !*res.Allow && res.AnsweredBy == "" && !res.Dismiss && !res.Cancel && !res.Late
					switch {
					case detachable && userAllowed && res.Remembered:
						want = "covered"
					case detachable && userAllowed:
						want = "approved"
					case userDenied:
						want = "denied"
					}
				}
			}
		}
		if got == want {
			if want == "covered" {
				hits["recovered_covered"]++
			} else if want == "approved" {
				hits["recovered_approved"]++
			} else if want == "denied" {
				hits["recovered_denied"]++
			} else {
				hits["recovered_other"]++
			}
		} else {
			t.Fatalf("RecoveredTerminalStatus(detachable=%v, status=%q, res=%+v) = %q, oracle %q", detachable, status, res, got, want)
		}
	}
	yes, no := true, false
	checkRecovered(witnessHits, false, "denied", nil)
	checkRecovered(witnessHits, true, "resolved", nil)
	checkRecovered(witnessHits, true, "resolved", &proto.Resolution{Allow: &yes})
	checkRecovered(witnessHits, true, "resolved", &proto.Resolution{Allow: &yes, Remembered: true})
	checkRecovered(witnessHits, true, "resolved", &proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant})
	checkRecovered(witnessHits, true, "resolved", &proto.Resolution{Allow: &no})
	checkRecovered(witnessHits, false, "resolved", &proto.Resolution{Allow: &no})
	checkRecovered(witnessHits, true, "resolved", &proto.Resolution{Allow: &yes, Dismiss: true})
	checkRecovered(witnessHits, true, "resolved", &proto.Resolution{Allow: &yes, Late: true})

	// RestartInvalidationNotified oracle.
	checkRestart := func(hits map[string]int, ix proto.Interaction) {
		t.Helper()
		got := cardpolicy.RestartInvalidationNotified(ix)
		want := !ix.Resumable && ix.MachineID != "" && ix.SessionID != "" && (ix.ToolName == "ask_user" || ix.CanClarify)
		if got != want {
			t.Fatalf("RestartInvalidationNotified(%+v) = %v, oracle %v", ix, got, want)
		}
		if got {
			hits["restart_notified"]++
		} else {
			hits["restart_not"]++
		}
	}
	checkRestart(witnessHits, proto.Interaction{MachineID: "box", SessionID: "s1", ToolName: "ask_user"})
	checkRestart(witnessHits, proto.Interaction{MachineID: "box", SessionID: "s1", ToolName: "ask_user", Resumable: true})
	checkRestart(witnessHits, proto.Interaction{MachineID: "box", SessionID: "s1", CanClarify: true})
	checkRestart(witnessHits, proto.Interaction{MachineID: "", SessionID: "s1", ToolName: "ask_user"})
	checkRestart(witnessHits, proto.Interaction{MachineID: "box", SessionID: "", ToolName: "ask_user"})
	checkRestart(witnessHits, proto.Interaction{MachineID: "box", SessionID: "s1", ToolName: "Bash"})

	// SafeInteractionSummary never leaks secret payloads, input, editable
	// text, screen text or question body, stays single-line and bounded.
	const marker = "SYNTHETIC-PRIVATE-VALUE-42"
	checkSummary := func(hits map[string]int, ix proto.Interaction, wantSecret bool) {
		t.Helper()
		got := cardpolicy.SafeInteractionSummary(ix)
		if strings.Contains(got, marker) {
			t.Fatalf("SafeInteractionSummary leaked private marker: %q (ix secret=%v fields=%v)", got, ix.Secret, ix.Fields)
		}
		if strings.ContainsAny(got, "\n\r") {
			t.Fatalf("SafeInteractionSummary returned multiple lines: %q", got)
		}
		if n := utf8.RuneCountInString(got); n > cardpolicy.InvalidationsSummaryRunes {
			t.Fatalf("SafeInteractionSummary length %d exceeds %d: %q", n, cardpolicy.InvalidationsSummaryRunes, got)
		}
		if wantSecret && utf8.RuneCountInString(got) > cardpolicy.InvalidationsLabelRunes {
			t.Fatalf("secret summary length %d exceeds label bound %d", utf8.RuneCountInString(got), cardpolicy.InvalidationsLabelRunes)
		}
		hasSecretField := false
		for _, f := range ix.Fields {
			if f.Secret {
				hasSecretField = true
			}
		}
		if cardpolicy.HasSecretField(ix) != hasSecretField {
			t.Fatalf("HasSecretField(%+v) = %v, oracle %v", ix.Fields, cardpolicy.HasSecretField(ix), hasSecretField)
		}
		if hasSecretField {
			hits["safe_summary_has_secret_field"]++
		}
		if ix.Secret {
			hits["safe_summary_secret_card"]++
		}
		if ix.Secret || hasSecretField {
			hits["safe_summary_secret_branch"]++
		} else {
			hits["safe_summary_nonsecret_branch"]++
		}
		if !strings.Contains(got, marker) && !strings.ContainsAny(got, "\n\r") && utf8.RuneCountInString(got) <= cardpolicy.InvalidationsSummaryRunes {
			hits["safe_summary"]++
		}
	}
	base := proto.Interaction{
		ID: "ix_safe", Kind: proto.IxQuestion, ToolName: "Bash", ToolTitle: "Run tests",
		Summary: "Run the test suite", Reason: "safe reason",
		ToolInput: []byte(`{"command":"` + marker + `"}`), EditableText: marker, Screen: marker,
		Plan: "Run unit tests.",
		Questions: []proto.Question{{Question: "Run the tests?", Body: marker, Header: "Header",
			Options: []proto.QuestionOption{{Label: "Yes", Description: marker}, {Label: "No"}}}},
		Fields: []proto.Field{{Key: "key", Label: "Label", Placeholder: marker}},
	}
	checkSummary(witnessHits, base, false)
	secretCard := base
	secretCard.Secret = true
	checkSummary(witnessHits, secretCard, true)
	secretFieldCard := base
	secretFieldCard.Fields = []proto.Field{{Key: "k", Label: "Key", Secret: true, Placeholder: marker}}
	checkSummary(witnessHits, secretFieldCard, true)
	checkSummary(witnessHits, proto.Interaction{Kind: proto.IxPlan, ToolName: "ExitPlanMode", Plan: "Run unit tests.", ToolInput: []byte(marker), EditableText: marker, Screen: marker}, false)
	checkSummary(witnessHits, proto.Interaction{Kind: proto.IxPermission, Summary: "Apply the local change", ToolInput: []byte(marker), EditableText: marker, Screen: marker}, false)
	checkSummary(witnessHits, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(marker), EditableText: marker, Screen: marker}, false)
	witnessHits["has_secret_field"]++

	// ValidateClarifyQuestion boundary around 1000 runes.
	checkClarify := func(hits map[string]int, text string) {
		t.Helper()
		got := cardpolicy.ValidateClarifyQuestion(text)
		trimmed := strings.TrimSpace(text)
		wantErr := trimmed == "" || utf8.RuneCountInString(trimmed) > cardpolicy.ClarifyQuestionRunes
		if (got != nil) != wantErr {
			t.Fatalf("ValidateClarifyQuestion(%q len=%d) err=%v, wantErr=%v", text, utf8.RuneCountInString(trimmed), got, wantErr)
		}
		if got != nil {
			hits["clarify_rejected"]++
		} else {
			hits["clarify_accepted"]++
		}
	}
	checkClarify(witnessHits, "")
	checkClarify(witnessHits, "   ")
	checkClarify(witnessHits, "Why?")
	checkClarify(witnessHits, strings.Repeat("a", 1000))
	checkClarify(witnessHits, strings.Repeat("a", 1001))
	checkClarify(witnessHits, strings.Repeat("\u00E9", 1000))
	checkClarify(witnessHits, strings.Repeat("\u00E9", 1001))
	rapidRequireWitnessHits(t, witnessHits, []string{
		"has_summary", "no_summary", "question_invalidation", "consumed_continuation", "origin_send_wake",
		"recovered_covered", "recovered_approved", "recovered_denied", "recovered_other",
		"restart_notified", "restart_not",
		"safe_summary", "safe_summary_secret_card", "safe_summary_has_secret_field",
		"safe_summary_secret_branch", "safe_summary_nonsecret_branch", "has_secret_field",
		"clarify_rejected", "clarify_accepted",
		"status:resolved", "status:approved", "status:covered", "status:denied", "status:expired",
		"status:replaced", "status:stale", "status:cancelled", "status:dismissed", "status:failed",
		"status:unknown", "status:", "status:other",
	})

	rapid.Check(t, func(rt *rapid.T) {
		toPtr := func(v bool) *bool { return &v }
		textSamples := rapid.IntRange(24, 40).Draw(rt, "text_samples")
		for i := 0; i < textSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			status := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, lb("status"))]
			id := rapidString(rt, lb("id"), 12)
			text := rapidString(rt, lb("text"), 16)
			summary := ""
			if rapid.Bool().Draw(rt, lb("has_summary")) {
				summary = "summary_" + rapidString(rt, lb("summary"), 8)
			}
			checkResultText(genHits, id, status, summary, text)
		}
		recSamples := rapid.IntRange(8, 16).Draw(rt, "recovered_samples")
		statusChoices := []string{"resolved", "denied", "expired", ""}
		for i := 0; i < recSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			detach := rapid.Bool().Draw(rt, lb("rec_detach"))
			status := statusChoices[rapid.IntRange(0, len(statusChoices)-1).Draw(rt, lb("rec_status"))]
			var res *proto.Resolution
			switch rapid.IntRange(0, 3).Draw(rt, lb("rec_variant")) {
			case 0:
				res = &proto.Resolution{Allow: toPtr(true), Remembered: true, Reason: rapidString(rt, lb("rec_reason"), 8), Message: rapidString(rt, lb("rec_msg"), 8)}
			case 1:
				res = &proto.Resolution{Allow: toPtr(true), Remembered: false, Reason: rapidString(rt, lb("rec_reason"), 8), Message: rapidString(rt, lb("rec_msg"), 8)}
			case 2:
				res = &proto.Resolution{Allow: toPtr(false), Remembered: rapid.Bool().Draw(rt, lb("rec_rem")), Reason: rapidString(rt, lb("rec_reason"), 8), Message: rapidString(rt, lb("rec_msg"), 8)}
			default:
				if rapid.Bool().Draw(rt, lb("rec_nil")) {
					res = nil
				} else {
					res = &proto.Resolution{Allow: toPtr(rapid.Bool().Draw(rt, lb("rec_allow"))), AnsweredBy: []string{"", proto.AnsweredByAssistant}[rapid.IntRange(0, 1).Draw(rt, lb("rec_by"))], Dismiss: rapid.Bool().Draw(rt, lb("rec_dismiss")), Late: rapid.Bool().Draw(rt, lb("rec_late")), Message: rapidString(rt, lb("rec_msg"), 8)}
				}
			}
			checkRecovered(genHits, detach, status, res)
		}
		restartSamples := rapid.IntRange(8, 16).Draw(rt, "restart_samples")
		for i := 0; i < restartSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			ix := proto.Interaction{
				MachineID:  []string{"", "box"}[rapid.IntRange(0, 1).Draw(rt, lb("rs_machine"))],
				SessionID:  []string{"", "s1"}[rapid.IntRange(0, 1).Draw(rt, lb("rs_session"))],
				ToolName:   []string{"ask_user", "Bash"}[rapid.IntRange(0, 1).Draw(rt, lb("rs_tool"))],
				CanClarify: rapid.Bool().Draw(rt, lb("rs_clarify")),
				Resumable:  rapid.Bool().Draw(rt, lb("rs_resumable")),
			}
			checkRestart(genHits, ix)
		}
		clarifySamples := rapid.IntRange(8, 16).Draw(rt, "clarify_samples")
		for i := 0; i < clarifySamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			ch := []string{"a", "\u00E9", "\u4E2D"}[rapid.IntRange(0, 2).Draw(rt, lb("ch"))]
			switch rapid.IntRange(0, 2).Draw(rt, lb("cl_kind")) {
			case 0:
				checkClarify(genHits, strings.Repeat(ch, rapid.IntRange(1, 1000).Draw(rt, lb("accepted_len"))))
			case 1:
				checkClarify(genHits, strings.Repeat(" ", rapid.IntRange(0, 5).Draw(rt, lb("empty_len"))))
			default:
				checkClarify(genHits, strings.Repeat(ch, rapid.IntRange(1001, 1010).Draw(rt, lb("long_len"))))
			}
		}
	})
	rapidRequireBranchHits(t, genHits, []string{
		"has_summary", "no_summary",
		"status:resolved", "status:approved", "status:covered", "status:denied", "status:expired",
		"status:replaced", "status:stale", "status:cancelled", "status:dismissed", "status:failed",
		"status:unknown", "status:", "status:other",
		"recovered_covered", "recovered_approved", "recovered_denied", "recovered_other",
		"restart_notified", "restart_not", "clarify_rejected", "clarify_accepted",
	})
}

func TestRapidApprovalNoticeTransformsAndResolutionHelpers(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	langs := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	checkStale := func(hits map[string]int, ix proto.Interaction, lang i18n.Lang, now time.Time) {
		t.Helper()
		notice := cardpolicy.DraftAgeNotice(lang, ix.CreatedAt, now)
		age := now.Sub(ix.CreatedAt)
		if ix.CreatedAt.IsZero() || age < cardpolicy.DraftAgeAfter {
			if notice != "" {
				t.Fatalf("DraftAgeNotice too young/zero = %q", notice)
			}
			hits["stale_empty_notice"]++
		} else {
			if notice == "" {
				t.Fatalf("DraftAgeNotice old enough returned empty")
			}
			hits["stale_notice"]++
		}
		got := cardpolicy.ApplyStalenessNotice(ix, lang, now)
		second := cardpolicy.ApplyStalenessNotice(got, lang, now)
		if !reflect.DeepEqual(got, second) {
			t.Fatalf("ApplyStalenessNotice not idempotent: first=%+v second=%+v", got, second)
		}
		want := ix
		if notice != "" {
			switch {
			case ix.Summary == "":
				want.Summary = notice
			case ix.Summary == notice || strings.HasPrefix(ix.Summary, notice+"\n"):
			default:
				want.Summary = notice + "\n\n" + ix.Summary
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ApplyStalenessNotice(%+v) = %+v, oracle %+v (notice=%q)", ix, got, want, notice)
		}
		switch {
		case ix.Summary == "":
			hits["stale_empty_summary"]++
		case notice != "" && (ix.Summary == notice || strings.HasPrefix(ix.Summary, notice+"\n")):
			hits["stale_already_noticed"]++
		default:
			hits["stale_summary_kept"]++
		}
	}
	witness := proto.Interaction{ID: "ix", Kind: proto.IxPermission, ToolName: "Bash", Summary: "Run tests",
		EditableText: "keep me", DraftSHA256: "abc", ToolInput: []byte(`{"x":1}`)}
	checkStale(witnessHits, witness, i18n.En, base) // zero CreatedAt
	witness.CreatedAt = base.Add(-30 * time.Minute)
	checkStale(witnessHits, witness, i18n.En, base)
	witness.CreatedAt = base.Add(-2 * time.Hour)
	checkStale(witnessHits, witness, i18n.En, base)
	noSummary := witness
	noSummary.Summary = ""
	checkStale(witnessHits, noSummary, i18n.En, base)
	notice := cardpolicy.DraftAgeNotice(i18n.En, witness.CreatedAt, base)
	already := witness
	already.Summary = notice + "\n\n" + witness.Summary
	checkStale(witnessHits, already, i18n.En, base)

	// ApplyCoordinationNotice is idempotent and preserves frozen payload fields.
	checkCoord := func(hits map[string]int, ix proto.Interaction, lang i18n.Lang, notice string) {
		t.Helper()
		orig := ix
		got := cardpolicy.ApplyCoordinationNotice(ix, lang, notice)
		if got.EditableText != orig.EditableText || got.DraftSHA256 != orig.DraftSHA256 || !reflect.DeepEqual(got.ToolInput, orig.ToolInput) {
			t.Fatalf("ApplyCoordinationNotice mutated frozen fields")
		}
		second := cardpolicy.ApplyCoordinationNotice(got, lang, notice)
		if !reflect.DeepEqual(got, second) {
			t.Fatalf("ApplyCoordinationNotice not idempotent: first=%+v second=%+v", got, second)
		}
		trimmed := strings.TrimSpace(notice)
		if trimmed == "" {
			if !reflect.DeepEqual(got, orig) {
				t.Fatalf("empty coordination notice changed card")
			}
			hits["coord_empty"]++
			return
		}
		if strings.Contains(got.Summary, trimmed) {
			hits["coord_applied"]++
		} else {
			t.Fatalf("ApplyCoordinationNotice summary %q missing notice %q", got.Summary, trimmed)
		}
	}
	coordCard := proto.Interaction{ID: "ix_coord", Kind: proto.IxPermission, ToolName: "message_send",
		Summary: "Send hello", EditableText: "keep", DraftSHA256: "hash", ToolInput: []byte(`{"x":1}`)}
	checkCoord(witnessHits, coordCard, i18n.En, "")
	checkCoord(witnessHits, coordCard, i18n.En, "   ")
	checkCoord(witnessHits, coordCard, i18n.En, "Another message was sent")
	checkCoord(witnessHits, proto.Interaction{ID: "ix_coord2", Summary: ""}, i18n.En, "Notice")
	checkCoord(witnessHits, proto.Interaction{ID: "ix_coord3", Summary: "Send hello\n\n" + i18n.T(i18n.En, "assistant-outbound.send_body", i18n.Args{"text": ""}) + "hello"}, i18n.En, "Notice")

	// UserHandledResult mapping.
	checkHandled := func(hits map[string]int, res proto.Resolution) {
		t.Helper()
		got := cardpolicy.UserHandledResult(res)
		want := "answered"
		switch {
		case res.Allow != nil && *res.Allow:
			want = "allowed"
		case res.Allow != nil:
			want = "denied"
		case res.Approve != nil && *res.Approve:
			want = "approved"
		case res.Approve != nil:
			want = "rejected"
		}
		if got == want {
			hits["handled_"+want]++
		} else {
			t.Fatalf("UserHandledResult(%+v) = %q, oracle %q", res, got, want)
		}
	}
	checkHandled(witnessHits, proto.Resolution{Allow: &[]bool{true}[0]})
	checkHandled(witnessHits, proto.Resolution{Allow: &[]bool{false}[0]})
	checkHandled(witnessHits, proto.Resolution{Approve: &[]bool{true}[0]})
	checkHandled(witnessHits, proto.Resolution{Approve: &[]bool{false}[0]})
	checkHandled(witnessHits, proto.Resolution{})
	checkHandled(witnessHits, proto.Resolution{Allow: &[]bool{true}[0], Approve: &[]bool{false}[0]})

	// InteractionEnded names the interaction and the right terminal reason.
	ended := map[string]string{
		"resolved": "answered", "dismissed": "dismissed", "expired": "expired", "cancelled": "cancelled",
	}
	for status, word := range ended {
		err := cardpolicy.InteractionEnded("ix_9", status)
		if err == nil || !strings.Contains(err.Error(), "ix_9") || !strings.Contains(err.Error(), word) {
			t.Fatalf("InteractionEnded(%q) = %v, want id and %q", status, err, word)
		}
		witnessHits["ended_known"]++
	}
	for _, status := range []string{"", "unknown", "pending"} {
		err := cardpolicy.InteractionEnded("ix_9", status)
		if err == nil || !strings.Contains(err.Error(), "ix_9") || !strings.Contains(err.Error(), "no pending interaction") {
			t.Fatalf("InteractionEnded(%q) = %v", status, err)
		}
		witnessHits["ended_unknown"]++
	}

	// EscalationResult is deterministic background JSON carrying the message.
	checkEscalation := func(hits map[string]int, msg string) {
		t.Helper()
		first, err := cardpolicy.EscalationResult(msg)
		if err != nil {
			t.Fatalf("EscalationResult(%q): %v", msg, err)
		}
		second, err := cardpolicy.EscalationResult(msg)
		if err != nil || first != second {
			t.Fatalf("EscalationResult not deterministic: %q vs %q (%v)", first, second, err)
		}
		var decoded struct {
			Background bool   `json:"background"`
			Message    string `json:"message"`
		}
		if err := json.Unmarshal([]byte(first), &decoded); err != nil {
			t.Fatalf("EscalationResult not JSON: %v (%q)", err, first)
		} else if decoded.Background && decoded.Message == msg {
			hits["escalation_result"]++
		} else {
			t.Fatalf("EscalationResult decoded = %+v, want background + %q", decoded, msg)
		}
	}
	checkEscalation(witnessHits, `The card went one level up its custody chain, to "lead".`)
	checkEscalation(witnessHits, "")
	checkEscalation(witnessHits, "line1\nline2 <tag> & done")
	rapidRequireWitnessHits(t, witnessHits, []string{
		"stale_empty_notice", "stale_notice", "stale_empty_summary", "stale_already_noticed",
		"stale_summary_kept", "coord_empty", "coord_applied",
		"handled_allowed", "handled_denied", "handled_approved", "handled_rejected", "handled_answered",
		"ended_known", "ended_unknown", "escalation_result",
	})

	rapid.Check(t, func(rt *rapid.T) {
		staleSamples := rapid.IntRange(6, 12).Draw(rt, "stale_samples")
		for i := 0; i < staleSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			lang := langs[rapid.IntRange(0, len(langs)-1).Draw(rt, lb("lang"))]
			ix := proto.Interaction{
				ID: "ix_stale", Kind: proto.IxPermission, ToolName: "Bash",
				Summary:      []string{"", "Keep this", "first line\nsecond line"}[rapid.IntRange(0, 2).Draw(rt, lb("summary"))],
				EditableText: "edit", DraftSHA256: "hash", ToolInput: []byte(`{"a":1}`),
			}
			if !rapid.Bool().Draw(rt, lb("zero_created")) {
				ageMinutes := []int{0, 30, 59, 60, 61, 120, 600}[rapid.IntRange(0, 6).Draw(rt, lb("age"))]
				ix.CreatedAt = base.Add(-time.Duration(ageMinutes) * time.Minute)
			}
			if rapid.Bool().Draw(rt, lb("pre_noticed")) && ix.Summary != "" {
				notice := cardpolicy.DraftAgeNotice(lang, ix.CreatedAt, base)
				ix.Summary = notice + "\n\n" + ix.Summary
			}
			checkStale(genHits, ix, lang, base)
		}
		coordSamples := rapid.IntRange(6, 12).Draw(rt, "coord_samples")
		coord := proto.Interaction{ID: "ix_coord", Kind: proto.IxPermission, ToolName: "message_send",
			Summary: "Send hello", EditableText: "keep", DraftSHA256: "hash", ToolInput: []byte(`{"x":1}`)}
		for i := 0; i < coordSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			lang := langs[rapid.IntRange(0, len(langs)-1).Draw(rt, lb("clang"))]
			notice := "Notice " + rapidString(rt, lb("notice"), 8)
			if rapid.Bool().Draw(rt, lb("empty_notice")) {
				notice = []string{"", "   "}[rapid.IntRange(0, 1).Draw(rt, lb("empty_form"))]
			}
			checkCoord(genHits, coord, lang, notice)
		}
		handledSamples := rapid.IntRange(8, 16).Draw(rt, "handled_samples")
		for i := 0; i < handledSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			toPtr := func(v bool) *bool { return &v }
			var res proto.Resolution
			switch rapid.IntRange(0, 4).Draw(rt, lb("handled_kind")) {
			case 0:
				res.Allow = toPtr(true)
			case 1:
				res.Allow = toPtr(false)
			case 2:
				res.Approve = toPtr(true)
			case 3:
				res.Approve = toPtr(false)
			}
			checkHandled(genHits, res)
		}
		endedSamples := rapid.IntRange(8, 16).Draw(rt, "ended_samples")
		knownStatuses := []string{"resolved", "dismissed", "expired", "cancelled"}
		unknownStatuses := []string{"", "unknown", "pending"}
		knownWords := map[string]string{"resolved": "answered", "dismissed": "dismissed", "expired": "expired", "cancelled": "cancelled"}
		for i := 0; i < endedSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			id := "ix_" + rapidString(rt, lb("ended_id"), 8)
			if rapid.Bool().Draw(rt, lb("ended_known")) {
				status := knownStatuses[rapid.IntRange(0, len(knownStatuses)-1).Draw(rt, lb("known_status"))]
				err := cardpolicy.InteractionEnded(id, status)
				if err != nil && strings.Contains(err.Error(), id) && strings.Contains(err.Error(), knownWords[status]) {
					genHits["ended_known"]++
				} else {
					rt.Fatalf("InteractionEnded known(%q, %q) = %v", id, status, err)
				}
			} else {
				status := unknownStatuses[rapid.IntRange(0, len(unknownStatuses)-1).Draw(rt, lb("unknown_status"))]
				err := cardpolicy.InteractionEnded(id, status)
				if err != nil && strings.Contains(err.Error(), id) && strings.Contains(err.Error(), "no pending interaction") {
					genHits["ended_unknown"]++
				} else {
					rt.Fatalf("InteractionEnded unknown(%q, %q) = %v", id, status, err)
				}
			}
		}
		escalationSamples := rapid.IntRange(4, 10).Draw(rt, "escalation_samples")
		for i := 0; i < escalationSamples; i++ {
			checkEscalation(genHits, rapidString(rt, fmtLabel("message", i), 24))
		}
	})
	rapidRequireBranchHits(t, genHits, []string{
		"stale_empty_notice", "stale_notice", "stale_empty_summary", "stale_already_noticed",
		"stale_summary_kept", "coord_empty", "coord_applied",
		"handled_allowed", "handled_denied", "handled_approved", "handled_rejected", "handled_answered",
		"ended_known", "ended_unknown", "escalation_result",
	})
}

// --- Inbox routing and grounding --------------------------------------------

func rapidOpaquePlaceholderOracle(preview string) bool {
	s := strings.TrimSpace(preview)
	if s == "" {
		return false
	}
	count := 0
	for s != "" {
		if s[0] != '[' {
			return false
		}
		close := strings.IndexByte(s, ']')
		if close < 0 {
			return false
		}
		token := strings.ToLower(s[1:close])
		if token != "\u5361\u7247" && token != "card" && token != "\u30ab\u30fc\u30c9" { // i18n-ignore: matched placeholders
			return false
		}
		count++
		s = s[close+1:]
		i := 0
		for i < len(s) {
			r := rune(s[i])
			if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
				i++
				continue
			}
			break
		}
		s = s[i:]
	}
	return count > 0
}

func rapidEffectiveCoverageOracle(conn *assistantwire.InboxConnector, preview string) (connectorwire.ContentCoverage, string) {
	if conn != nil && conn.ContentCoverage != "" {
		return conn.ContentCoverage, conn.ContentCoverageReason
	}
	if rapidOpaquePlaceholderOracle(preview) {
		return connectorwire.ContentCoverageOpaque, "card_opaque"
	}
	return connectorwire.ContentCoverageUnknown, ""
}

func rapidNewestContextLineOracle(contextText string) string {
	s := contextText
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "background history") && strings.Contains(trimmed, ":") {
			s = strings.Join(lines[:i], "\n")
			break
		}
	}
	for _, marker := range []string{"\u2014\u2014 \u65b0\u6d88\u606f \u2014\u2014", "\u2014\u2014 New messages \u2014\u2014", "\u2014\u2014 \u65b0\u7740\u30e1\u30c3\u30bb\u30fc\u30b8 \u2014\u2014"} { // i18n-ignore: separators
		if idx := strings.LastIndex(s, marker); idx >= 0 {
			s = s[idx+len(marker):]
		}
	}
	s = strings.TrimSpace(s)
	lines = strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if idx := strings.Index(line, ": "); idx >= 0 {
			return strings.TrimSpace(line[idx+2:])
		}
		if idx := strings.Index(line, "\uff1a"); idx >= 0 { // i18n-ignore: CJK separator
			return strings.TrimSpace(line[idx+len("\uff1a"):]) // i18n-ignore: CJK separator
		}
		return line
	}
	return ""
}

func TestRapidInboxRouteRoutingAndCoverage(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	checkOffload := func(hits map[string]int, originInbox, originKnown, permission, turnKnown, unattended bool, ownership cardpolicy.InboxOwnership) {
		t.Helper()
		facts := cardpolicy.NewInboxRouteFacts(originInbox, originKnown, permission, turnKnown, unattended, ownership)
		got := cardpolicy.OffloadInboxToBackground(facts)
		want := reflect.DeepEqual(ownership, cardpolicy.OwnershipStandalone) && originKnown && originInbox &&
			(!permission || (turnKnown && unattended))
		if got != want {
			t.Fatalf("OffloadInboxToBackground(%+v) = %v, oracle %v", facts, got, want)
		}
		if got {
			hits["offload_true"]++
		} else {
			hits["offload_false"]++
		}
	}
	ownerships := []cardpolicy.InboxOwnership{cardpolicy.OwnershipUnknown, cardpolicy.OwnershipStandalone, cardpolicy.OwnershipSupervised}
	checkOffload(witnessHits, true, true, false, false, false, cardpolicy.OwnershipStandalone)
	checkOffload(witnessHits, true, true, true, true, true, cardpolicy.OwnershipStandalone)
	checkOffload(witnessHits, true, true, true, true, false, cardpolicy.OwnershipStandalone)
	checkOffload(witnessHits, true, true, true, false, false, cardpolicy.OwnershipStandalone)
	checkOffload(witnessHits, true, false, false, false, false, cardpolicy.OwnershipStandalone)
	checkOffload(witnessHits, false, true, false, false, false, cardpolicy.OwnershipStandalone)
	checkOffload(witnessHits, true, true, false, false, false, cardpolicy.OwnershipSupervised)
	checkOffload(witnessHits, true, true, false, false, false, cardpolicy.OwnershipUnknown)
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(12, 24).Draw(rt, "offload_samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			checkOffload(genHits,
				rapid.Bool().Draw(rt, lb("origin_inbox")),
				rapid.Bool().Draw(rt, lb("origin_known")),
				rapid.Bool().Draw(rt, lb("permission")),
				rapid.Bool().Draw(rt, lb("turn_known")),
				rapid.Bool().Draw(rt, lb("unattended")),
				ownerships[rapid.IntRange(0, len(ownerships)-1).Draw(rt, lb("ownership"))],
			)
		}
	})
	if cardpolicy.StandaloneHoldEnabled(false) != true || cardpolicy.StandaloneHoldEnabled(true) != false {
		t.Fatal("StandaloneHoldEnabled must be !unattended")
	}
	witnessHits["standalone_hold"]++

	stateNames := map[string]cardpolicy.InboxOwnership{
		cardpolicy.ReviewStateAccepted:  cardpolicy.OwnershipStandalone,
		cardpolicy.ReviewStateCancelled: cardpolicy.OwnershipStandalone,
	}
	checkOwnership := func(hits map[string]int, loaded, found, hasSuper bool, state string) {
		t.Helper()
		got := cardpolicy.OwnershipFromState(loaded, found, hasSuper, state)
		var want cardpolicy.InboxOwnership
		switch {
		case !loaded:
			want = cardpolicy.OwnershipUnknown
		case !found || !hasSuper:
			want = cardpolicy.OwnershipStandalone
		default:
			if known, ok := stateNames[state]; ok {
				want = known
			} else {
				want = cardpolicy.OwnershipSupervised
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("OwnershipFromState(%v,%v,%v,%q) = %v, oracle %v", loaded, found, hasSuper, state, got, want)
		}
		if reflect.DeepEqual(got, want) {
			if want == cardpolicy.OwnershipUnknown {
				hits["ownership_unknown"]++
			} else if want == cardpolicy.OwnershipSupervised {
				hits["ownership_supervised"]++
			} else {
				hits["ownership_standalone"]++
			}
		}
	}
	checkOwnership(witnessHits, false, false, false, "")
	checkOwnership(witnessHits, true, false, false, "")
	checkOwnership(witnessHits, true, true, false, "")
	checkOwnership(witnessHits, true, true, true, cardpolicy.ReviewStateAccepted)
	checkOwnership(witnessHits, true, true, true, cardpolicy.ReviewStateCancelled)
	checkOwnership(witnessHits, true, true, true, "in_progress")
	checkOwnership(witnessHits, true, true, true, "")
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(12, 24).Draw(rt, "ownership_samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			checkOwnership(genHits,
				true,
				rapid.Bool().Draw(rt, lb("found")),
				rapid.Bool().Draw(rt, lb("has_supervision")),
				[]string{"", "in_progress", cardpolicy.ReviewStateAccepted, cardpolicy.ReviewStateCancelled, "parked"}[rapid.IntRange(0, 4).Draw(rt, lb("state"))],
			)
			if !rapid.Bool().Draw(rt, lb("loaded_always")) {
				checkOwnership(genHits, false, rapid.Bool().Draw(rt, lb("found_off")), rapid.Bool().Draw(rt, lb("sup_off")), "parked")
			}
		}
	})

	origins := []string{"task", "inbox", "spawned", "extension", "", "user", "channel", "TASK", "task "}
	checkUnattended := func(hits map[string]int, origin string) {
		t.Helper()
		got := cardpolicy.UnattendedOriginKind(origin)
		want := origin == "task" || origin == "inbox" || origin == "spawned" || origin == "extension"
		if got != want {
			t.Fatalf("UnattendedOriginKind(%q) = %v, oracle %v", origin, got, want)
		}
		if got {
			hits["unattended_origin_true"]++
		} else {
			hits["unattended_origin_false"]++
		}
	}
	for _, origin := range origins {
		checkUnattended(witnessHits, origin)
	}
	checkSchedule := func(hits map[string]int, runSession, runMachine, session, taskMachine, sid, machine string) {
		t.Helper()
		got := cardpolicy.ScheduleTaskMatchesSession(runSession, runMachine, session, taskMachine, sid, machine)
		want := sid != "" && machine != "" &&
			((runSession == sid && runMachine == machine) || (session == sid && taskMachine == machine))
		if got != want {
			t.Fatalf("ScheduleTaskMatchesSession(%q,%q,%q,%q,%q,%q) = %v, oracle %v",
				runSession, runMachine, session, taskMachine, sid, machine, got, want)
		}
		if got {
			hits["schedule_match"]++
		} else {
			hits["schedule_no_match"]++
		}
	}
	checkSchedule(witnessHits, "s1", "m1", "", "", "s1", "m1")
	checkSchedule(witnessHits, "", "", "s2", "m2", "s2", "m2")
	checkSchedule(witnessHits, "s1", "m9", "", "", "s1", "m1")
	checkSchedule(witnessHits, "", "", "", "", "", "")
	vals := []string{"", "s1", "s2", "m1", "m2"}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(20, 32).Draw(rt, "schedule_samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			checkSchedule(genHits,
				vals[rapid.IntRange(0, len(vals)-1).Draw(rt, lb("rs"))],
				vals[rapid.IntRange(0, len(vals)-1).Draw(rt, lb("rm"))],
				vals[rapid.IntRange(0, len(vals)-1).Draw(rt, lb("s"))],
				vals[rapid.IntRange(0, len(vals)-1).Draw(rt, lb("tm"))],
				vals[rapid.IntRange(0, len(vals)-1).Draw(rt, lb("sid"))],
				vals[rapid.IntRange(0, len(vals)-1).Draw(rt, lb("machine"))],
			)
		}
	})
	checkManagerQuestion := func(hits map[string]int, kind, tool string) {
		t.Helper()
		got := cardpolicy.ManagerOwnedQuestion(kind, toolcaps.ForQuestion(tool))
		want := kind == "question" && (tool == "persona_triage" || tool == "persona_session_review" || tool == "persona_tool_loop")
		if got != want {
			t.Fatalf("ManagerOwnedQuestion(%q,%q) = %v, oracle %v", kind, tool, got, want)
		}
		if got {
			hits["manager_owned_question_true"]++
		} else {
			hits["manager_owned_question_false"]++
		}
	}
	for _, tc := range []struct {
		kind, tool string
		want       bool
	}{{"question", "persona_triage", true}, {"question", "persona_session_review", true},
		{"question", "persona_tool_loop", true}, {"question", "ask_user", false},
		{"permission", "persona_triage", false}, {"", "persona_triage", false}} {
		checkManagerQuestion(witnessHits, tc.kind, tc.tool)
	}
	checkBackgroundStart := func(hits map[string]int, err error, id, sourceID string) {
		t.Helper()
		got := cardpolicy.BackgroundStartSucceeded(err, id, sourceID)
		want := err == nil && id != "" && id != sourceID
		if got != want {
			t.Fatalf("BackgroundStartSucceeded(%v,%q,%q) = %v, oracle %v", err, id, sourceID, got, want)
		}
		if got {
			hits["background_start_true"]++
		} else {
			hits["background_start_false"]++
		}
	}
	for _, tc := range []struct {
		err          error
		id, sourceID string
		want         bool
	}{{nil, "bg1", "conv1", true}, {nil, "", "conv1", false}, {nil, "conv1", "conv1", false},
		{errors.New("boom"), "bg1", "conv1", false}} {
		checkBackgroundStart(witnessHits, tc.err, tc.id, tc.sourceID)
	}

	// EffectiveContentCoverage / EffectiveContextCoverage / NeedsReplyGroundingCheck.
	previews := []string{
		"", "hello", "[card]", "[Card]", "[\u5361\u7247]", "[\u30ab\u30fc\u30c9]", "  [card]  ", "[card] [card]",
		"[card]\n[\u5361\u7247]", "[card", "card", "[card] extra", "[card]x", "[unknown]",
	}
	checkCoverage := func(hits map[string]int, conn *assistantwire.InboxConnector, preview string) {
		t.Helper()
		gotCov, gotReason := cardpolicy.EffectiveContentCoverage(conn, preview)
		wantCov, wantReason := rapidEffectiveCoverageOracle(conn, preview)
		if gotCov != wantCov || gotReason != wantReason {
			t.Fatalf("EffectiveContentCoverage(%+v, %q) = (%q,%q), oracle (%q,%q)", conn, preview, gotCov, gotReason, wantCov, wantReason)
		}
		need := cardpolicy.NeedsReplyGroundingCheck(conn, preview)
		wantNeed := wantCov == connectorwire.ContentCoveragePartial || wantCov == connectorwire.ContentCoverageOpaque
		if need != wantNeed {
			t.Fatalf("NeedsReplyGroundingCheck(%+v, %q) = %v, oracle %v", conn, preview, need, wantNeed)
		}
		if gotCov == wantCov && need == wantNeed {
			if gotCov == connectorwire.ContentCoverageOpaque {
				hits["coverage_opaque"]++
			} else if gotCov == connectorwire.ContentCoverageUnknown {
				hits["coverage_unknown"]++
			} else {
				hits["coverage_explicit"]++
			}
		}
	}
	for _, preview := range previews {
		checkCoverage(witnessHits, nil, preview)
		checkCoverage(witnessHits, &assistantwire.InboxConnector{}, preview)
	}
	for _, cov := range []connectorwire.ContentCoverage{connectorwire.ContentCoverageFull, connectorwire.ContentCoveragePartial, connectorwire.ContentCoverageOpaque} {
		checkCoverage(witnessHits, &assistantwire.InboxConnector{ContentCoverage: cov, ContentCoverageReason: "explicit"}, "[card]")
	}
	rapid.Check(t, func(rt *rapid.T) {
		coverageSamples := rapid.IntRange(10, 20).Draw(rt, "coverage_samples")
		for i := 0; i < coverageSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			preview := previews[rapid.IntRange(0, len(previews)-1).Draw(rt, lb("preview"))]
			var conn *assistantwire.InboxConnector
			switch rapid.IntRange(0, 2).Draw(rt, lb("conn")) {
			case 0:
			case 1:
				conn = &assistantwire.InboxConnector{}
			default:
				cov := []connectorwire.ContentCoverage{connectorwire.ContentCoverageFull, connectorwire.ContentCoveragePartial, connectorwire.ContentCoverageOpaque}[rapid.IntRange(0, 2).Draw(rt, lb("cov"))]
				conn = &assistantwire.InboxConnector{ContentCoverage: cov, ContentCoverageReason: "reason"}
			}
			checkCoverage(genHits, conn, preview)
		}
		unattendedSamples := rapid.IntRange(8, 16).Draw(rt, "unattended_samples")
		for i := 0; i < unattendedSamples; i++ {
			checkUnattended(genHits, origins[rapid.IntRange(0, len(origins)-1).Draw(rt, fmtLabel("origin", i))])
		}
		managerSamples := rapid.IntRange(8, 16).Draw(rt, "manager_samples")
		for i := 0; i < managerSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			checkManagerQuestion(genHits,
				[]string{"question", "permission", ""}[rapid.IntRange(0, 2).Draw(rt, lb("mq_kind"))],
				[]string{"persona_triage", "persona_session_review", "persona_tool_loop", "ask_user"}[rapid.IntRange(0, 3).Draw(rt, lb("mq_tool"))],
			)
		}
		backgroundSamples := rapid.IntRange(8, 16).Draw(rt, "background_samples")
		for i := 0; i < backgroundSamples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			var err error
			if rapid.Bool().Draw(rt, lb("bg_err")) {
				err = errors.New("boom")
			}
			checkBackgroundStart(genHits, err,
				[]string{"", "bg1", "conv1"}[rapid.IntRange(0, 2).Draw(rt, lb("bg_id"))],
				[]string{"conv1", "other"}[rapid.IntRange(0, 1).Draw(rt, lb("bg_source"))],
			)
		}
	})

	contexts := []string{
		"", "AlertBot: [card]", "AlertBot: [\u5361\u7247]", "Bot: [\u30ab\u30fc\u30c9]\n",
		"Speaker: hello\n\nSpeaker2: [card]\n",
		"Current: [card]\nBackground history (unverified):\nOld: [card]",
		"Old: [card]\n\u2014\u2014 \u65b0\u6d88\u606f \u2014\u2014\nNew: [\u5361\u7247]",
		"Old: [card]\n\u2014\u2014 New messages \u2014\u2014\nNew: hello",
		"Only line without colon",
		"Speaker\uff1a\u4e2d\u6587\u5192\u53f7 [card]",
	}
	checkContext := func(hits map[string]int, conn *assistantwire.InboxConnector, ctx string) {
		t.Helper()
		gotCov, gotReason := cardpolicy.EffectiveContextCoverage(conn, ctx)
		var wantCov connectorwire.ContentCoverage
		var wantReason string
		if conn != nil && conn.ContentCoverage != "" {
			wantCov, wantReason = conn.ContentCoverage, conn.ContentCoverageReason
		} else {
			wantCov, wantReason = rapidEffectiveCoverageOracle(nil, rapidNewestContextLineOracle(ctx))
		}
		if gotCov != wantCov || gotReason != wantReason {
			t.Fatalf("EffectiveContextCoverage(%+v, %q) = (%q,%q), oracle (%q,%q)", conn, ctx, gotCov, gotReason, wantCov, wantReason)
		}
		if gotCov == wantCov && gotReason == wantReason {
			if conn != nil && conn.ContentCoverage != "" {
				hits["context_coverage_explicit"]++
			} else {
				hits["context_coverage_inferred"]++
			}
		}
	}
	for _, ctx := range contexts {
		checkContext(witnessHits, nil, ctx)
		checkContext(witnessHits, &assistantwire.InboxConnector{}, ctx)
	}
	checkContext(witnessHits, &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoverageFull, ContentCoverageReason: "full"}, "AlertBot: [card]")
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(10, 20).Draw(rt, "context_samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			ctx := contexts[rapid.IntRange(0, len(contexts)-1).Draw(rt, lb("context"))]
			var conn *assistantwire.InboxConnector
			switch rapid.IntRange(0, 2).Draw(rt, lb("ctx_conn")) {
			case 0:
			case 1:
				conn = &assistantwire.InboxConnector{}
			default:
				conn = &assistantwire.InboxConnector{ContentCoverage: []connectorwire.ContentCoverage{connectorwire.ContentCoverageFull, connectorwire.ContentCoveragePartial, connectorwire.ContentCoverageOpaque}[rapid.IntRange(0, 2).Draw(rt, lb("ctx_cov"))], ContentCoverageReason: "reason"}
			}
			checkContext(genHits, conn, ctx)
		}
	})
	witnessRequired := []string{
		"offload_true", "offload_false", "standalone_hold", "ownership_unknown", "ownership_supervised",
		"ownership_standalone", "unattended_origin_true", "unattended_origin_false", "schedule_match",
		"schedule_no_match", "manager_owned_question_true", "manager_owned_question_false",
		"background_start_true", "background_start_false", "coverage_opaque",
		"coverage_unknown", "coverage_explicit", "context_coverage_explicit", "context_coverage_inferred",
	}
	rapidRequireWitnessHits(t, witnessHits, witnessRequired)
	rapidRequireBranchHits(t, genHits, []string{
		"offload_true", "offload_false", "ownership_unknown", "ownership_supervised", "ownership_standalone",
		"unattended_origin_true", "unattended_origin_false", "schedule_match", "schedule_no_match",
		"manager_owned_question_true", "manager_owned_question_false", "background_start_true",
		"background_start_false", "coverage_opaque", "coverage_unknown", "coverage_explicit",
		"context_coverage_explicit", "context_coverage_inferred",
	})
}

func TestRapidInboxGroundingAndLinkPrepending(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	// Non-partial/opaque coverage never downgrades and returns links unchanged.
	checkNoDowngrade := func(hits map[string]int, conn *assistantwire.InboxConnector, candidate string) {
		t.Helper()
		existing := []assistantwire.InboxSuggestionLink{{Title: "Old", URL: "https://example.com/old"}}
		dg, text, note, links, cov, reason, n := cardpolicy.EvaluateInboxReplyGrounding(
			i18n.En, conn, "Alert", "preview", "context", candidate, "", existing)
		if !dg && text == "" && note == "" && n == 0 && cov == connectorwire.ContentCoverageFull && reason == "full" &&
			reflect.DeepEqual(links, existing) {
			hits["grounding_full_no_downgrade"]++
		} else {
			t.Fatalf("full coverage downgraded: dg=%v text=%q note=%q n=%d cov=%q reason=%q links=%+v", dg, text, note, n, cov, reason, links)
		}
	}
	fullConn := &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoverageFull, ContentCoverageReason: "full", URL: "https://example.com/card"}
	checkNoDowngrade(witnessHits, fullConn, "INC-8812 incident P0 https://evil.example.com/x")
	// Unknown coverage with a benign preview also never downgrades.
	noCov := &assistantwire.InboxConnector{URL: "https://example.com/card"}
	checkUnknownNoDowngrade := func(hits map[string]int, conn *assistantwire.InboxConnector, candidate string) {
		t.Helper()
		dg, _, _, _, cov, _, n := cardpolicy.EvaluateInboxReplyGrounding(i18n.En, conn, "Alert", "hello", "", candidate, "", nil)
		if !dg && n == 0 && cov == connectorwire.ContentCoverageUnknown {
			hits["grounding_unknown_no_downgrade"]++
		} else {
			t.Fatalf("unknown coverage downgraded: dg=%v n=%d cov=%q candidate=%q", dg, n, cov, candidate)
		}
	}
	checkUnknownNoDowngrade(witnessHits, noCov, "INC-8812")

	// Safe acknowledgements pass for partial/opaque coverage.
	checkSafeAck := func(hits map[string]int, conn *assistantwire.InboxConnector, draft string) {
		t.Helper()
		dg, _, _, _, _, _, n := cardpolicy.EvaluateInboxReplyGrounding(i18n.En, conn, "Alert title", "preview title", "Monitor: preview", draft, "", nil)
		if !dg && n == 0 {
			hits["grounding_safe_ack"]++
		} else {
			t.Fatalf("safe reply %q downgraded under %q coverage (n=%d)", draft, conn.ContentCoverage, n)
		}
	}
	for _, cov := range []connectorwire.ContentCoverage{connectorwire.ContentCoveragePartial, connectorwire.ContentCoverageOpaque} {
		conn := &assistantwire.InboxConnector{ContentCoverage: cov, ContentCoverageReason: "card_title_only",
			OpenURL: "https://applink.example.com/open", URL: "https://example.com/card"}
		for _, draft := range []string{"\u6536\u5230\uff0c\u6211\u770b\u4e0b", "\u597d\u7684", "Got it, checking", "Which ticket?"} {
			checkSafeAck(witnessHits, conn, draft)
		}
	}

	// Ungrounded identifier downgrades and prepends the original card link,
	// deduplicating and trimming existing links to the five-link cap.
	checkDowngrade := func(hits map[string]int, conn *assistantwire.InboxConnector, lang i18n.Lang, existing []assistantwire.InboxSuggestionLink) {
		t.Helper()
		preview, context := "preview title", "Monitor: preview"
		wantCov, wantReason := connectorwire.ContentCoverageOpaque, "card_opaque"
		if conn != nil && conn.ContentCoverage != "" {
			wantCov, wantReason = conn.ContentCoverage, conn.ContentCoverageReason
		} else {
			preview, context = "[\u5361\u7247]", "Monitor: [\u5361\u7247]"
		}
		dg, text, note, links, cov, reason, n := cardpolicy.EvaluateInboxReplyGrounding(
			lang, conn, "Alert title", preview, context, "\u6536\u5230\uff0c\u6211\u9a6c\u4e0a\u6392\u67e5 INC-8812\uff08pay.core.gateway P0\uff09", "", existing)
		if !dg || n == 0 {
			t.Fatalf("ungrounded identifiers did not downgrade: dg=%v n=%d (conn=%+v preview=%q context=%q)", dg, n, conn, preview, context)
		}
		if cov != wantCov || reason != wantReason {
			t.Fatalf("downgrade metadata = (%q,%q), want (%q,%q)", cov, reason, wantCov, wantReason)
		}
		if text == "" || note == "" {
			t.Fatalf("downgrade returned empty text/note")
		}
		// Independent link oracle: original valid HTTP(S) card URL first, then
		// non-empty deduplicated existing URLs up to five links.
		var orig string
		if conn != nil {
			for _, raw := range []string{conn.OpenURL, conn.URL} {
				u := strings.TrimSpace(raw)
				if u == "" || !(strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")) {
					continue
				}
				rest := strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
				hostPart := strings.SplitN(rest, "/", 2)[0]
				if hostPart == "" || strings.Contains(hostPart, "@") {
					continue
				}
				orig = u
				break
			}
		}
		var wantLinks []assistantwire.InboxSuggestionLink
		seen := map[string]bool{}
		if orig != "" {
			wantLinks = append(wantLinks, assistantwire.InboxSuggestionLink{Title: i18n.T(lang, "assistant-inbox.grounding_open_original"), URL: orig})
			seen[orig] = true
		}
		for _, l := range existing {
			if len(wantLinks) >= 5 {
				break
			}
			u := strings.TrimSpace(l.URL)
			if u == "" || seen[u] {
				continue
			}
			seen[u] = true
			wantLinks = append(wantLinks, l)
		}
		if len(wantLinks) == 0 {
			wantLinks = nil
		}
		if dg && n > 0 && reflect.DeepEqual(links, wantLinks) {
			hits["grounding_downgrade"]++
		} else {
			t.Fatalf("downgrade links = %+v, oracle %+v", links, wantLinks)
		}
	}
	connPartial := &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoveragePartial,
		ContentCoverageReason: "card_title_only", OpenURL: "https://applink.example.com/open", URL: "https://example.com/card"}
	checkDowngrade(witnessHits, connPartial, i18n.En, nil)
	checkDowngrade(witnessHits, connPartial, i18n.ZhHans, []assistantwire.InboxSuggestionLink{
		{Title: "A", URL: "https://example.com/card"}, // duplicate of URL? OpenURL differs
		{Title: "B", URL: "https://example.com/open"},
		{Title: "C", URL: "  https://example.com/c "},
		{Title: "D", URL: ""},
		{Title: "E", URL: "https://example.com/e"},
		{Title: "F", URL: "https://example.com/f"},
		{Title: "G", URL: "https://example.com/g"},
	})
	checkDowngrade(witnessHits, &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoverageOpaque, ContentCoverageReason: "card_opaque"},
		i18n.Ja, []assistantwire.InboxSuggestionLink{{Title: "X", URL: "https://example.com/x"}})
	// Legacy opaque placeholder with URL only.
	legacyConn := &assistantwire.InboxConnector{URL: "https://example.com/message/1"}
	checkDowngrade(witnessHits, legacyConn, i18n.En, nil)
	// Invalid original URLs (userinfo, non-http, missing host) are skipped.
	checkDowngrade(witnessHits, &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoveragePartial, ContentCoverageReason: "p",
		OpenURL: "https://user:pass@example.com/x", URL: "javascript:alert(1)"}, i18n.En, nil)
	checkDowngrade(witnessHits, &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoveragePartial, ContentCoverageReason: "p",
		OpenURL: "   ", URL: "https://example.com/ok"}, i18n.En, nil)
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		urls := []string{"", "  https://example.com/a  ", "https://example.com/b", "https://example.com/a",
			"https://example.com/c", "https://example.com/d", "https://example.com/e", "https://example.com/f"}
		langs := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			switch rapid.IntRange(0, 3).Draw(rt, lb("variant")) {
			case 0:
				conn := &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoverageFull, ContentCoverageReason: "full", URL: "https://example.com/" + rapidString(rt, lb("full_url"), 6)}
				checkNoDowngrade(genHits, conn, "INC-8812 "+rapidString(rt, lb("cand"), 8)+" P0 https://evil.example.com/x")
			case 1:
				conn := &assistantwire.InboxConnector{URL: "https://example.com/" + rapidString(rt, lb("unk_url"), 6)}
				checkUnknownNoDowngrade(genHits, conn, "INC-8812 "+rapidString(rt, lb("cand2"), 8))
			case 2:
				cov := []connectorwire.ContentCoverage{connectorwire.ContentCoveragePartial, connectorwire.ContentCoverageOpaque}[rapid.IntRange(0, 1).Draw(rt, lb("safe_cov"))]
				conn := &assistantwire.InboxConnector{ContentCoverage: cov, ContentCoverageReason: "card_title_only", OpenURL: "https://applink.example.com/open", URL: "https://example.com/card"}
				draft := []string{"\u6536\u5230\uff0c\u6211\u770b\u4e0b", "\u597d\u7684", "Got it, checking", "Which ticket?"}[rapid.IntRange(0, 3).Draw(rt, lb("draft"))]
				checkSafeAck(genHits, conn, draft)
			default:
				var conn *assistantwire.InboxConnector
				switch rapid.IntRange(0, 4).Draw(rt, lb("conn_kind")) {
				case 0:
					conn = &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoveragePartial, ContentCoverageReason: "card_title_only",
						OpenURL: "https://applink.example.com/open"}
				case 1:
					conn = &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoverageOpaque, ContentCoverageReason: "card_opaque",
						URL: "https://example.com/card"}
				case 2:
					conn = &assistantwire.InboxConnector{URL: "https://example.com/legacy"}
				case 3:
					conn = &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoveragePartial, ContentCoverageReason: "p",
						OpenURL: "https://example.com/card", URL: "https://example.com/other"}
				default:
					conn = &assistantwire.InboxConnector{ContentCoverage: connectorwire.ContentCoveragePartial, ContentCoverageReason: "p",
						OpenURL: "https://u:p@example.com/bad"}
				}
				lang := langs[rapid.IntRange(0, len(langs)-1).Draw(rt, lb("lang"))]
				n := rapid.IntRange(0, 7).Draw(rt, lb("links"))
				existing := make([]assistantwire.InboxSuggestionLink, 0, n)
				for i := 0; i < n; i++ {
					existing = append(existing, assistantwire.InboxSuggestionLink{
						Title: fmt.Sprintf("link%d", i),
						URL:   urls[rapid.IntRange(0, len(urls)-1).Draw(rt, fmtLabel(fmt.Sprintf("url_%d", sample), i))],
					})
				}
				checkDowngrade(genHits, conn, lang, existing)
			}
		}
	})
	rapidRequireWitnessHits(t, witnessHits, []string{
		"grounding_full_no_downgrade", "grounding_unknown_no_downgrade", "grounding_safe_ack",
		"grounding_downgrade",
	})
	rapidRequireBranchHits(t, genHits, []string{
		"grounding_full_no_downgrade", "grounding_unknown_no_downgrade", "grounding_safe_ack",
		"grounding_downgrade",
	})
}

// --- Push source guard ------------------------------------------------------

func TestRapidPushSourceGuardClassificationInvariants(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	reasons := []string{"", "priority", "acceptance", "only_owner_knows", "visible_to_others", "irreversible", "unknown"}
	classes := []proto.DecisionClass{"", proto.DecisionDirection, proto.DecisionOwnerKnows, proto.DecisionOutward,
		proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson}
	check := func(hits map[string]int, ix proto.Interaction, outboundVerb, escalated bool, whyOwner string) {
		t.Helper()
		own := cardpolicy.OwnCardSource(ix, outboundVerb)
		src := cardpolicy.InputCardSourceWithWhy(ix, outboundVerb, escalated, whyOwner)
		hub := cardpolicy.HubCardSource(ix, outboundVerb)
		if own == "" || src == "" {
			t.Fatalf("empty source for %+v: own=%q input=%q", ix, own, src)
		}
		for _, s := range []string{own, src} {
			cat, ok := cardpolicy.CategoryTable[s]
			if !ok {
				t.Fatalf("source %q from %+v missing from CategoryTable", s, ix)
			}
			if cat == cardpolicy.LedgerCatSubscribed {
				t.Fatalf("interaction source %q classified as subscribed alert", s)
			}
		}
		if hub != "" {
			if _, ok := cardpolicy.CategoryTable[hub]; !ok {
				t.Fatalf("hub source %q from %+v missing from CategoryTable", hub, ix)
			}
			if cardpolicy.CategoryOf(hub) == cardpolicy.LedgerCatSubscribed {
				t.Fatalf("hub source %q classified as subscribed alert", hub)
			}
		}
		cat := cardpolicy.CategoryOf(src)
		level := cardpolicy.PushLevelForSource(src, cat, ix)
		switch {
		case cat == 0:
			hits["source_category_none"]++
			if level != assistantwire.LevelP1 {
				t.Fatalf("category 0 source %q from %+v push level %q, want P1", src, ix, level)
			}
		case cat >= 1 && cat <= 6:
			hits["source_category_decision"]++
			if gate := cardpolicy.SourceGateClass(src); gate != assistantwire.PushGateDecision {
				t.Fatalf("decision source %q gate class %q, want decision", src, gate)
			}
			why := rapidWhyOwnerField(ix.ToolInput)
			priorityAskUser := ix.ToolName == "ask_user" && src == "decision_direction" && why == "priority"
			if priorityAskUser {
				hits["priority_ask_user_p1"]++
				if level != assistantwire.LevelP1 {
					t.Fatalf("priority ask_user source %q level %q, want P1", src, level)
				}
			} else if level != assistantwire.LevelP0 {
				t.Fatalf("decision source %q from %+v push level %q, want P0", src, ix, level)
			}
			if cardpolicy.HardOwnerOnlyDirect(ix, "") {
				hits["hard_source_decision"]++
			}
		default:
			// Category 7 is never produced by a card source.
			t.Fatalf("unexpected category %d for source %q", cat, src)
		}
		// The push source guard keeps hard owner cards tagged with a known
		// owner-decision source; subscribed alerts are never card sources.
		if cat < 0 || cat > 6 {
			t.Fatalf("push source %q has invalid category %d", src, cat)
		}
	}
	// Deterministic witnesses for each source class and hard case.
	baseQ := proto.Interaction{ID: "ix_1", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
		Questions: []proto.Question{{Question: "Which branch?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}}}
	check(witnessHits, baseQ, false, false, "")
	check(witnessHits, proto.Interaction{ID: "ix_2", Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: []byte(`{"why_owner":"priority"}`),
		Questions: []proto.Question{{Question: "Which shard?"}}}, false, false, "")
	check(witnessHits, proto.Interaction{ID: "ix_3", Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: []byte(`{"why_owner":"acceptance"}`),
		DecisionClass: proto.DecisionDirection, Questions: []proto.Question{{Question: "Which shard?"}}}, false, false, "")
	check(witnessHits, proto.Interaction{ID: "ix_4", Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: []byte(`{"owner_action":"spending"}`),
		DecisionClass: proto.DecisionMoney, Questions: []proto.Question{{Question: "Proceed?"}}}, false, false, "")
	check(witnessHits, proto.Interaction{ID: "ix_5", Kind: proto.IxPermission, ToolName: "Bash", OutwardWrite: true}, false, false, "")
	check(witnessHits, proto.Interaction{ID: "ix_6", Kind: proto.IxPermission, ToolName: "Bash", Secret: true}, false, false, "")
	check(witnessHits, proto.Interaction{ID: "ix_7", Kind: proto.IxPermission, ToolName: "persona_settings", DecisionClass: proto.DecisionOutward}, false, false, "")
	check(witnessHits, proto.Interaction{ID: "ix_8", Kind: proto.IxPermission, ToolName: "persona_settings", DecisionClass: proto.DecisionOwnerKnows,
		ToolInput: []byte(`{"tier1_fallback_tainted":true}`)}, false, false, "")
	check(witnessHits, proto.Interaction{ID: "ix_9", Kind: proto.IxPlan, ToolName: "ExitPlanMode"}, false, true, "")
	check(witnessHits, proto.Interaction{ID: "ix_10", Kind: proto.IxPlan, ToolName: "ExitPlanMode"}, true, true, "visible_to_others")

	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(14, 26).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			text := func(list []string) string {
				return list[rapid.IntRange(0, len(list)-1).Draw(rt, lb("pick"))]
			}
			question := []string{"Which branch?", "Proceed?", "Choose one?"}[rapid.IntRange(0, 2).Draw(rt, lb("question"))]
			var ix proto.Interaction
			switch rapid.IntRange(0, 3).Draw(rt, lb("variant")) {
			case 0:
				ix = proto.Interaction{ID: "ix_" + rapidString(rt, lb("id"), 6), Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
					Summary:   text([]string{"", "Approve change"}),
					Questions: []proto.Question{{Question: question, Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}}}
			case 1:
				ix = proto.Interaction{ID: "ix_" + rapidString(rt, lb("id"), 6), Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
					DecisionClass: classes[rapid.IntRange(1, len(classes)-1).Draw(rt, lb("class"))],
					Questions:     []proto.Question{{Question: question, Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}}}
			case 2:
				ix = proto.Interaction{ID: "ix_" + rapidString(rt, lb("id"), 6), Kind: proto.IxQuestion, ToolName: "ask_user",
					ToolInput: []byte(`{"why_owner":"priority"}`), Summary: text([]string{"", "Pick"}),
					Questions: []proto.Question{{Question: question, Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}}}
			default:
				ix = proto.Interaction{ID: "ix_" + rapidString(rt, lb("id"), 6), Kind: proto.IxQuestion, ToolName: "ask_user",
					ToolInput:     []byte(`{"owner_action":"spending"}`),
					DecisionClass: []proto.DecisionClass{proto.DecisionMoney, proto.DecisionOutward, proto.DecisionIrreversible}[rapid.IntRange(0, 2).Draw(rt, lb("hard_class"))],
					Questions:     []proto.Question{{Question: question, Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}}}
			}
			check(genHits, ix, rapid.Bool().Draw(rt, lb("outbound_verb")), rapid.Bool().Draw(rt, lb("escalated")),
				reasons[rapid.IntRange(0, len(reasons)-1).Draw(rt, lb("why_owner"))])
		}
	})
	rapidRequireWitnessHits(t, witnessHits, []string{
		"source_category_none", "source_category_decision", "priority_ask_user_p1", "hard_source_decision",
	})
	rapidRequireBranchHits(t, genHits, []string{
		"source_category_none", "source_category_decision", "priority_ask_user_p1", "hard_source_decision",
	})
}

func rapidWhyOwnerField(raw json.RawMessage) string {
	var rights struct {
		WhyOwner string `json:"why_owner"`
	}
	_ = json.Unmarshal(raw, &rights)
	return strings.TrimSpace(rights.WhyOwner)
}
