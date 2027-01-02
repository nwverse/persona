package meetingcore

import (
	"slices"
	"strings"
	"testing"
)

func TestClassifyJoinCodeAndAffordanceAndKeepsWaiting(t *testing.T) {
	wantReasons := map[int]string{
		121003:   JoinReasonNoPermission,
		99991672: JoinReasonNoPermission,
		99991676: JoinReasonNoPermission,
		121004:   JoinReasonMeetingUnavailable,
		121005:   JoinReasonMeetingNotFound,
		121006:   JoinReasonMeetingFull,
		121007:   JoinReasonBotBusy,
		121008:   JoinReasonMeetingLocked,
		121009:   JoinReasonPasswordRequired,
		121010:   JoinReasonPasswordWrong,
		121011:   JoinReasonPasswordAttempts,
		121012:   JoinReasonRateLimited,
		99991400: JoinReasonRateLimited,
		121013:   JoinReasonNotAllowed,
		121014:   JoinReasonNotStarted,
		121015:   JoinReasonSecurityBlocked,
		121016:   JoinReasonAgentsNotAllowed,
		121027:   JoinReasonAISummaryOff,
		121001:   JoinReasonJoinFailed,
		121002:   JoinReasonJoinFailed,
		999999:   JoinReasonJoinFailed,
		0:        JoinReasonJoinFailed,
	}
	for code, want := range wantReasons {
		if got := ClassifyJoinCode(code); got != want {
			t.Errorf("ClassifyJoinCode(%d) = %q, want %q", code, got, want)
		}
	}

	for _, tc := range []struct {
		reason    string
		retryable bool
		action    string
	}{
		{JoinReasonPasswordRequired, true, JoinActionPassword},
		{JoinReasonPasswordWrong, true, JoinActionPassword},
		{JoinReasonNoPermission, true, JoinActionEnablePermissions},
		{JoinReasonMeetingNotFound, false, JoinActionNone},
		{JoinReasonMeetingUnavailable, false, JoinActionNone},
		{JoinReasonPasswordAttempts, false, JoinActionNone},
		{JoinReasonSecurityBlocked, false, JoinActionNone},
		{JoinReasonNotAllowed, false, JoinActionNone},
		{JoinReasonNotStartedTimeout, false, JoinActionNone},
		{JoinReasonNotStarted, false, JoinActionNone},
		{JoinReasonBotBusy, true, JoinActionNone},
		{JoinReasonRateLimited, true, JoinActionNone},
		{JoinReasonJoinFailed, true, JoinActionNone},
	} {
		r, a := JoinAffordance(tc.reason)
		if r != tc.retryable || a != tc.action {
			t.Errorf("JoinAffordance(%q) = (%v, %q), want (%v, %q)", tc.reason, r, a, tc.retryable, tc.action)
		}
	}

	for code, want := range map[int]bool{
		121001: false, 121002: false, 121003: false, 121005: false, 121007: false,
		121009: false, 121016: false, 121027: false, 99991672: false,
		121014: true, 121012: true, 99991400: true, 0: true, 129999: true,
	} {
		if got := KeepsWaitingCode(code); got != want {
			t.Errorf("KeepsWaitingCode(%d) = %v, want %v", code, got, want)
		}
	}
}

func TestNoticeCalendarLeaveEndedAndMaterialErrorClassification(t *testing.T) {
	for code, want := range map[int]bool{99991672: true, 99991676: true, 99991679: true, 121003: true, 121005: false} {
		if got := IsNoticeRefusedCode(code); got != want {
			t.Errorf("IsNoticeRefusedCode(%d) = %v, want %v", code, got, want)
		}
	}
	for code, want := range map[int]bool{99991679: true, 99991672: true, 191002: true, 193001: false} {
		if got := IsCalendarScopeCode(code); got != want {
			t.Errorf("IsCalendarScopeCode(%d) = %v, want %v", code, got, want)
		}
	}
	for code, want := range map[int]bool{193001: true, 193002: true, 193003: true, 191002: false} {
		if got := IsCalendarGoneCode(code); got != want {
			t.Errorf("IsCalendarGoneCode(%d) = %v, want %v", code, got, want)
		}
	}
	if !IsBenignLeaveError(131006, false, "") || !IsBenignLeaveError(121104, false, "") ||
		!IsBenignLeaveError(129999, true, "Bot is not in meeting") ||
		!IsBenignLeaveError(129999, true, "会议已结束") || // i18n-ignore: third-party Feishu error text
		IsBenignLeaveError(99991672, true, "missing scope") || IsBenignLeaveError(0, false, "not in meeting") {
		t.Fatal("IsBenignLeaveError mismatch")
	}
	if !IsMeetingEndedError(20001, false, "") || !IsMeetingEndedError(129000, true, "meeting has ended") ||
		IsMeetingEndedError(99991672, true, "missing scope") {
		t.Fatal("IsMeetingEndedError mismatch")
	}

	if got := ClassifyMaterialError("docx", 99991672, true, "need [docx:document:readonly]", false); !strings.Contains(got, "docx:document:readonly") {
		t.Fatalf("ClassifyMaterialError(scope) = %q", got)
	}
	if got := ClassifyMaterialError("im", 1770032, true, "", false); got != "bot does not have permission to download this chat resource" {
		t.Fatalf("ClassifyMaterialError(im forbidden) = %q", got)
	}
	if got := ClassifyChatError("im", 1770032, false); got != "bot does not have permission to download this chat image" {
		t.Fatalf("ClassifyChatError(im forbidden) = %q", got)
	}
	if got := ClassifyChatError("doc", 0, true); got != "file exceeds size limit" {
		t.Fatalf("ClassifyChatError(tooLarge) = %q", got)
	}
	if got := ClassifyChatError("im", 99991672, false); got != "missing Feishu app permission (im:resource)" {
		t.Fatalf("ClassifyChatError(im scope) = %q", got)
	}

	mErr := NewMissingRealtimeEndpointError([]string{"extra", "status"})
	if !slices.Equal(mErr.ResponseKeys(), []string{"extra", "status"}) || !strings.Contains(mErr.Error(), "websocket_url") {
		t.Fatalf("MissingRealtimeEndpointError = %v %v", mErr, mErr.ResponseKeys())
	}
}
