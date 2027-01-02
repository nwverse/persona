// Package meetingcore holds the portable Feishu video-conferencing (VC) REST protocol,
// calendar queries, error-code classification, shared cloud-document reading, event
// decoding, and caption time alignment shared by the built-in Lark module and the
// standalone Lark extension without importing Persona Core.
//
//persona:layer library
package meetingcore

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
)

// Feishu VC, calendar, and Open Platform error codes classified by the meeting client and join state machine.
const (
	CodeMeetingJoinInternalError = 121001
	CodeMeetingJoinInvalidParam  = 121002
	CodeMeetingNoPermission      = 121003
	CodeMeetingUnavailable       = 121004
	CodeMeetingNotExist          = 121005 // invite->join race on BotJoin; wrong/expired number on BotJoinByNumber
	CodeMeetingFull              = 121006
	CodeBotBusy                  = 121007
	CodeMeetingLocked            = 121008
	CodePasswordRequired         = 121009
	CodePasswordWrong            = 121010
	CodePasswordAttempts         = 121011
	CodeJoinRateLimited          = 121012
	CodeMeetingNotAllowed        = 121013
	CodeMeetingNotStarted        = 121014
	CodeSecurityBlocked          = 121015
	CodeAgentsNotAllowed         = 121016
	CodeAISummaryOff             = 121027
	CodeBotNotInMeeting          = 121104 // bot not in meeting on leave: benign success
	CodeMeetingNotFound          = 131006 // meeting already ended / not found on leave: benign success
	CodeMeetingEnded             = 20001  // bots/events sentinel when the meeting has ended
	CodeCalendarScopeMissing     = 191002
	CodeCalendarEventNotFound    = 193001
	CodeCalendarNoPermission     = 193002
	CodeCalendarEventDeleted     = 193003
	CodeRateLimited              = botcodec.CodeRateLimited // 99991400
	CodeAppScopeMissing          = 99991672
	CodeUserScopeMissing         = 99991676
	CodeUserTokenScopeMissing    = 99991679
)

// Canonical join-failure reasons and follow-up actions matching schema/wire/lark-meeting-join.schema.json.
const (
	JoinReasonNotStarted         = "not_started"
	JoinReasonMeetingNotFound    = "meeting_not_found"
	JoinReasonBotBusy            = "bot_busy"
	JoinReasonMeetingFull        = "meeting_full"
	JoinReasonMeetingLocked      = "meeting_locked"
	JoinReasonNotAllowed         = "not_allowed"
	JoinReasonSecurityBlocked    = "security_blocked"
	JoinReasonPasswordRequired   = "password_required"
	JoinReasonPasswordWrong      = "password_wrong"
	JoinReasonPasswordAttempts   = "password_attempts"
	JoinReasonAgentsNotAllowed   = "agents_not_allowed"
	JoinReasonAISummaryOff       = "ai_summary_off"
	JoinReasonNoPermission       = "no_permission"
	JoinReasonMeetingUnavailable = "meeting_unavailable"
	JoinReasonRateLimited        = "rate_limited"
	JoinReasonNotStartedTimeout  = "not_started_timeout"
	JoinReasonJoinFailed         = "join_failed"

	JoinActionNone              = "none"
	JoinActionPassword          = "password"
	JoinActionEnablePermissions = "enable_permissions"
)

// ErrMeetingEnded is returned when Feishu reports that a meeting has already ended.
var ErrMeetingEnded = errors.New("lark meeting has ended")

// MissingRealtimeEndpointError reports that GET /open-apis/vc/v1/realtime/endpoint succeeded without a
// recognized WebSocket URL field. ResponseKeys holds only sanitized top-level JSON key names, never field values.
type MissingRealtimeEndpointError struct {
	keys []string
}

// NewMissingRealtimeEndpointError constructs a missing-endpoint error from sanitized top-level keys.
func NewMissingRealtimeEndpointError(keys []string) *MissingRealtimeEndpointError {
	return &MissingRealtimeEndpointError{keys: keys}
}

func (e *MissingRealtimeEndpointError) Error() string {
	return "feishu realtime endpoint: response did not contain websocket_url"
}

func (e *MissingRealtimeEndpointError) ResponseKeys() []string { return e.keys }

var pickReasons = map[int]string{
	CodeMeetingNoPermission: JoinReasonNoPermission,
	CodeAppScopeMissing:     JoinReasonNoPermission,
	CodeUserScopeMissing:    JoinReasonNoPermission,
	CodeMeetingUnavailable:  JoinReasonMeetingUnavailable,
	CodeMeetingNotExist:     JoinReasonMeetingNotFound,
	CodeMeetingFull:         JoinReasonMeetingFull,
	CodeBotBusy:             JoinReasonBotBusy,
	CodeMeetingLocked:       JoinReasonMeetingLocked,
	CodePasswordRequired:    JoinReasonPasswordRequired,
	CodePasswordWrong:       JoinReasonPasswordWrong,
	CodePasswordAttempts:    JoinReasonPasswordAttempts,
	CodeJoinRateLimited:     JoinReasonRateLimited,
	CodeRateLimited:         JoinReasonRateLimited,
	CodeMeetingNotAllowed:   JoinReasonNotAllowed,
	CodeMeetingNotStarted:   JoinReasonNotStarted,
	CodeSecurityBlocked:     JoinReasonSecurityBlocked,
	CodeAgentsNotAllowed:    JoinReasonAgentsNotAllowed,
	CodeAISummaryOff:        JoinReasonAISummaryOff,
}

// ClassifyJoinCode maps a Feishu bots/join error code at the owner-pick call site (no prior invite)
// to its canonical join reason. Unknown codes map to JoinReasonJoinFailed.
func ClassifyJoinCode(code int) string {
	if reason, ok := pickReasons[code]; ok {
		return reason
	}
	return JoinReasonJoinFailed
}

// JoinAffordance reports whether retrying the join as-is may succeed and what follow-up action to offer.
func JoinAffordance(reason string) (retryable bool, action string) {
	switch reason {
	case JoinReasonPasswordRequired, JoinReasonPasswordWrong:
		return true, JoinActionPassword
	case JoinReasonNoPermission:
		return true, JoinActionEnablePermissions
	case JoinReasonMeetingNotFound, JoinReasonMeetingUnavailable,
		JoinReasonPasswordAttempts, JoinReasonSecurityBlocked,
		JoinReasonNotAllowed, JoinReasonNotStartedTimeout,
		JoinReasonNotStarted:
		return false, JoinActionNone
	}
	return true, JoinActionNone
}

// KeepsWaitingCode reports whether a waiting join attempt that failed with code should keep polling.
// Permanent refusals and 121001/121002 stop immediately; not_started, rate_limited, and unknown
// transient failures continue waiting.
func KeepsWaitingCode(code int) bool {
	switch code {
	case CodeMeetingJoinInternalError, CodeMeetingJoinInvalidParam:
		return false
	}
	switch ClassifyJoinCode(code) {
	case JoinReasonNotStarted, JoinReasonRateLimited, JoinReasonJoinFailed:
		return true
	}
	return false
}

// IsNoticeRefusedCode reports whether Feishu refused the in-meeting announcement for missing permission.
func IsNoticeRefusedCode(code int) bool {
	switch code {
	case CodeAppScopeMissing, CodeUserScopeMissing, CodeUserTokenScopeMissing, CodeMeetingNoPermission:
		return true
	}
	return false
}

// IsCalendarScopeCode reports whether Feishu refused a calendar call for missing calendar scope.
func IsCalendarScopeCode(code int) bool {
	switch code {
	case CodeUserTokenScopeMissing, CodeAppScopeMissing, CodeCalendarScopeMissing:
		return true
	}
	return false
}

// IsCalendarGoneCode reports whether Feishu reported a calendar event or series as missing, unauthorized, or deleted.
func IsCalendarGoneCode(code int) bool {
	switch code {
	case CodeCalendarEventNotFound, CodeCalendarNoPermission, CodeCalendarEventDeleted:
		return true
	}
	return false
}

// IsBenignLeaveError reports whether a bots/leave error means the meeting already ended or the bot already left.
func IsBenignLeaveError(code int, hasAPI bool, msg string) bool {
	switch code {
	case CodeMeetingNotFound, CodeBotNotInMeeting:
		return true
	}
	if !hasAPI {
		return false
	}
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "not in meeting") ||
		(strings.Contains(lower, "meeting") && (strings.Contains(lower, "not found") || strings.Contains(lower, "ended"))) ||
		(strings.Contains(lower, "not") && strings.Contains(lower, "participant")) ||
		strings.Contains(msg, "已结束") // i18n-ignore: third-party Feishu error text
}

// IsMeetingEndedError reports whether a bots/events failure indicates the meeting has ended.
func IsMeetingEndedError(code int, hasAPI bool, msg string) bool {
	if code == CodeMeetingEnded {
		return true
	}
	return hasAPI && IsMeetingEndedMessage(msg)
}

// ClassifyChatError turns a Feishu resource or document lookup error into a concise, secret-free reason
// for meeting-artifact persistence.
func ClassifyChatError(kind string, code int, tooLarge bool) string {
	if tooLarge {
		return "file exceeds size limit"
	}
	switch code {
	case CodeAppScopeMissing:
		if kind == "im" {
			return "missing Feishu app permission (im:resource)"
		}
		return "missing Feishu app permission"
	case 99991663, 99991664, 99991668, 99991671, 1770032, 131006, 1254302, 230002, http.StatusForbidden:
		if kind == "im" {
			return "bot does not have permission to download this chat image"
		}
		return "bot does not have access to this document"
	case 1770002, 131005, 1254040, 230011, http.StatusNotFound:
		if kind == "im" {
			return "meeting chat image is not downloadable via IM resource API"
		}
		return "document not found or inaccessible"
	default:
		if code > 0 {
			return fmt.Sprintf("could not read content (Feishu API code %d)", code)
		}
		return "could not read content (request failed)"
	}
}
