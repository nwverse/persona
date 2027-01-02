package meetingcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
)

const (
	// JoinMaxAttempts is the number of BotJoin attempts on transient 121005 invite-to-join races.
	JoinMaxAttempts = 4
	// JoinRetryWait is the delay between BotJoin retries on 121005.
	JoinRetryWait = 1500 * time.Millisecond
)

// CallFunc sends one authenticated Feishu OpenAPI JSON request using the app's tenant token.
type CallFunc func(ctx context.Context, op, method, path string, in, out any) error

// UserCallFunc sends one Feishu OpenAPI JSON request using a caller-supplied user access token.
type UserCallFunc func(ctx context.Context, userToken, op, method, path string, in, out any) error

// ErrorInfoFunc extracts the platform API code, message, API-error presence, and size-limit flag from err.
type ErrorInfoFunc func(err error) (code int, msg string, hasAPI bool, tooLarge bool)

// SleepFunc waits for d or returns early when ctx is done.
type SleepFunc func(ctx context.Context, d time.Duration) error

// Client executes Feishu VC, calendar, and shared-document REST operations over caller-supplied transport callbacks.
type Client struct {
	call         CallFunc
	callAsUser   UserCallFunc
	errorInfo    ErrorInfoFunc
	sleep        SleepFunc
	extraDocHost string
}

// NewClient constructs a portable meeting REST client over call (tenant token), callAsUser (user token),
// and errorInfo (transport error extractor).
func NewClient(call CallFunc, callAsUser UserCallFunc, errorInfo ErrorInfoFunc) *Client {
	return &Client{
		call:       call,
		callAsUser: callAsUser,
		errorInfo:  errorInfo,
		sleep:      defaultSleep,
	}
}

// WithSleep overrides the retry wait function used by BotJoin (tests).
func (c *Client) WithSleep(fn SleepFunc) *Client {
	if fn != nil {
		c.sleep = fn
	}
	return c
}

// WithExtraDocHost registers an additional recognized cloud-document host (such as a private domain or test server).
func (c *Client) WithExtraDocHost(host string) *Client {
	c.extraDocHost = strings.ToLower(strings.TrimSpace(host))
	return c
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) errInfo(err error) (code int, msg string, hasAPI bool, tooLarge bool) {
	if err == nil || c.errorInfo == nil {
		return 0, "", false, false
	}
	return c.errorInfo(err)
}

// BotJoin joins a live meeting by meeting number (join_type 1), echoing callID when supplied.
// Code 121005 (transient invite-to-join race) is retried up to JoinMaxAttempts times; other errors fail fast.
func (c *Client) BotJoin(ctx context.Context, meetingNo, callID string) (string, error) {
	meetingNo = strings.TrimSpace(meetingNo)
	if meetingNo == "" {
		return "", errors.New("feishu bot join: meeting_no is required")
	}
	in := map[string]any{
		"join_identify": map[string]string{"meeting_no": meetingNo},
		"join_type":     1,
	}
	if cid := strings.TrimSpace(callID); cid != "" {
		in["call_id"] = cid
	}
	var lastErr error
	for attempt := 1; attempt <= JoinMaxAttempts; attempt++ {
		var out struct {
			MeetingID string `json:"meeting_id"`
			ID        string `json:"id"`
			Meeting   struct {
				ID string `json:"id"`
			} `json:"meeting"`
		}
		err := c.call(ctx, "bot join", http.MethodPost, "/open-apis/vc/v1/bots/join", in, &out)
		if err == nil {
			id := firstNonEmptyString(out.MeetingID, out.Meeting.ID, out.ID)
			if id == "" {
				return "", errors.New("feishu bot join: response did not contain meeting_id")
			}
			return id, nil
		}
		lastErr = err
		code, _, _, _ := c.errInfo(err)
		if code == CodeMeetingNotExist && attempt < JoinMaxAttempts {
			if sleepErr := c.sleep(ctx, JoinRetryWait); sleepErr != nil {
				return "", sleepErr
			}
			continue
		}
		return "", err
	}
	return "", lastErr
}

// BotLeave removes the bot from a meeting, treating benign leave errors (131006, 121104, already ended) as nil.
func (c *Client) BotLeave(ctx context.Context, meetingID string) error {
	meetingID = strings.TrimSpace(meetingID)
	if meetingID == "" {
		return errors.New("feishu bot leave: meeting_id is required")
	}
	err := c.call(ctx, "bot leave", http.MethodPost, "/open-apis/vc/v1/bots/leave", map[string]string{"meeting_id": meetingID}, nil)
	if err == nil {
		return nil
	}
	code, msg, hasAPI, _ := c.errInfo(err)
	if IsBenignLeaveError(code, hasAPI, msg) {
		return nil
	}
	return err
}

// BotEvents polls one page of in-meeting events from GET /open-apis/vc/v1/bots/events.
// When Feishu reports code 20001 or "meeting has ended", it returns EventsPage with Ended()=true and an error wrapping ErrMeetingEnded.
func (c *Client) BotEvents(ctx context.Context, meetingID, pageToken string, pageSize int) (EventsPage, error) {
	meetingID = strings.TrimSpace(meetingID)
	if meetingID == "" {
		return EventsPage{}, errors.New("feishu bot events: meeting_id is required")
	}
	q := url.Values{"meeting_id": {meetingID}}
	if tok := strings.TrimSpace(pageToken); tok != "" {
		q.Set("page_token", tok)
	}
	if pageSize > 0 {
		q.Set("page_size", strconv.Itoa(pageSize))
	}
	var raw json.RawMessage
	err := c.call(ctx, "bot events", http.MethodGet, "/open-apis/vc/v1/bots/events?"+q.Encode(), nil, &raw)
	if err != nil {
		code, msg, hasAPI, _ := c.errInfo(err)
		if IsMeetingEndedError(code, hasAPI, msg) {
			return EventsPage{ended: true}, fmt.Errorf("%w: %w", ErrMeetingEnded, err)
		}
		return EventsPage{}, err
	}
	return ParseMeetingEventsPage(raw)
}

// MeetingParticipant is one participant returned by GET /open-apis/vc/v1/meetings/{id}.
type MeetingParticipant struct {
	userName  string
	openID    string
	userType  int
	status    int
	joinTime  int64
	leaveTime int64
}

func (p MeetingParticipant) UserName() string { return p.userName }
func (p MeetingParticipant) OpenID() string   { return p.openID }
func (p MeetingParticipant) UserType() int    { return p.userType }
func (p MeetingParticipant) Status() int      { return p.status }
func (p MeetingParticipant) JoinTime() int64  { return p.joinTime }
func (p MeetingParticipant) LeaveTime() int64 { return p.leaveTime }

// MeetingInfo is the meeting summary returned by GET /open-apis/vc/v1/meetings/{id}.
type MeetingInfo struct {
	meetingID        string
	meetingNo        string
	topic            string
	status           int
	startTime        int64
	endTime          int64
	participantCount int
	participants     []MeetingParticipant
}

func (m MeetingInfo) MeetingID() string                  { return m.meetingID }
func (m MeetingInfo) MeetingNo() string                  { return m.meetingNo }
func (m MeetingInfo) Topic() string                      { return m.topic }
func (m MeetingInfo) Status() int                        { return m.status }
func (m MeetingInfo) StartTime() int64                   { return m.startTime }
func (m MeetingInfo) EndTime() int64                     { return m.endTime }
func (m MeetingInfo) ParticipantCount() int              { return m.participantCount }
func (m MeetingInfo) Participants() []MeetingParticipant { return m.participants }

// MeetingGet reads a meeting's status (3 = ended), topic, and participants from GET /open-apis/vc/v1/meetings/{id}.
func (c *Client) MeetingGet(ctx context.Context, meetingID string) (MeetingInfo, error) {
	meetingID = strings.TrimSpace(meetingID)
	if meetingID == "" {
		return MeetingInfo{}, errors.New("feishu meeting get: meeting_id is required")
	}
	var out struct {
		Meeting *rawMeetingDetail `json:"meeting"`
		rawMeetingDetail
	}
	path := "/open-apis/vc/v1/meetings/" + url.PathEscape(meetingID) + "?with_participants=true&user_id_type=open_id"
	if err := c.call(ctx, "meeting get", http.MethodGet, path, nil, &out); err != nil {
		return MeetingInfo{}, err
	}
	d := out.rawMeetingDetail
	if out.Meeting != nil {
		d = *out.Meeting
		if len(d.Participants) == 0 && len(out.rawMeetingDetail.Participants) > 0 {
			d.Participants = out.rawMeetingDetail.Participants
		}
		if d.ParticipantCount.Int64() == 0 && out.rawMeetingDetail.ParticipantCount.Int64() > 0 {
			d.ParticipantCount = out.rawMeetingDetail.ParticipantCount
		}
	}
	participants := make([]MeetingParticipant, 0, len(d.Participants))
	for _, p := range d.Participants {
		name := firstNonEmptyString(p.UserName, p.Name)
		oid := p.openID()
		if name == "" && oid == "" {
			continue
		}
		participants = append(participants, MeetingParticipant{
			userName:  name,
			openID:    oid,
			userType:  int(p.UserType.Int64()),
			status:    int(p.Status.Int64()),
			joinTime:  firstNonZeroInt64(p.JoinTime.Int64(), p.FirstJoinTime.Int64()),
			leaveTime: firstNonZeroInt64(p.LeaveTime.Int64(), p.FinalLeaveTime.Int64()),
		})
	}
	return MeetingInfo{
		meetingID:        firstNonEmptyString(d.ID, d.MeetingID, meetingID),
		meetingNo:        strings.TrimSpace(d.MeetingNo),
		topic:            strings.TrimSpace(d.Topic),
		status:           int(d.Status.Int64()),
		startTime:        d.StartTime.Int64(),
		endTime:          d.EndTime.Int64(),
		participantCount: int(d.ParticipantCount.Int64()),
		participants:     participants,
	}, nil
}

// RealtimeEndpoint holds a pre-authenticated realtime WebSocket URL and always redacts itself when formatted or marshaled.
type RealtimeEndpoint struct {
	websocketURL string
}

const redactedRealtimeEndpoint = "<redacted realtime endpoint>"

// NewRealtimeEndpoint wraps a pre-authenticated realtime WebSocket URL.
func NewRealtimeEndpoint(wsURL string) RealtimeEndpoint {
	return RealtimeEndpoint{websocketURL: strings.TrimSpace(wsURL)}
}

func (e RealtimeEndpoint) WebSocketURL() string { return e.websocketURL }
func (e RealtimeEndpoint) Empty() bool          { return e.websocketURL == "" }

func (e RealtimeEndpoint) String() string {
	if e.websocketURL == "" {
		return ""
	}
	return redactedRealtimeEndpoint
}

func (e RealtimeEndpoint) GoString() string {
	if e.websocketURL == "" {
		return "meetingcore.RealtimeEndpoint{}"
	}
	return "meetingcore.RealtimeEndpoint{<redacted>}"
}

func (e RealtimeEndpoint) MarshalText() ([]byte, error) { return []byte(e.String()), nil }
func (e RealtimeEndpoint) MarshalJSON() ([]byte, error) { return json.Marshal(e.String()) }

// RealtimeEndpoint fetches the pre-authenticated realtime WebSocket endpoint for a live meeting as the app.
func (c *Client) RealtimeEndpoint(ctx context.Context, meetingID string) (RealtimeEndpoint, error) {
	meetingID = strings.TrimSpace(meetingID)
	if meetingID == "" {
		return RealtimeEndpoint{}, errors.New("feishu realtime endpoint: meeting_id is required")
	}
	return decodeRealtimeEndpoint(func(path string, out any) error {
		return c.call(ctx, "realtime endpoint", http.MethodGet, path, nil, out)
	}, meetingID)
}

// RealtimeEndpointAsUser fetches the pre-authenticated realtime WebSocket endpoint as the supplied user token.
func (c *Client) RealtimeEndpointAsUser(ctx context.Context, meetingID, userToken string) (RealtimeEndpoint, error) {
	meetingID, userToken = strings.TrimSpace(meetingID), strings.TrimSpace(userToken)
	if meetingID == "" {
		return RealtimeEndpoint{}, errors.New("feishu realtime endpoint: meeting_id is required")
	}
	if userToken == "" {
		return RealtimeEndpoint{}, errors.New("feishu realtime endpoint: a user token is required")
	}
	return decodeRealtimeEndpoint(func(path string, out any) error {
		return c.callAsUser(ctx, userToken, "realtime endpoint", http.MethodGet, path, nil, out)
	}, meetingID)
}

func decodeRealtimeEndpoint(get func(path string, out any) error, meetingID string) (RealtimeEndpoint, error) {
	var rawData json.RawMessage
	path := "/open-apis/vc/v1/realtime/endpoint?meeting_id=" + url.QueryEscape(meetingID)
	if err := get(path, &rawData); err != nil {
		return RealtimeEndpoint{}, err
	}
	var out struct {
		WebsocketURL      string `json:"websocket_url"`
		WebsocketURLCamel string `json:"websocketUrl"`
		WSURL             string `json:"ws_url"`
		URL               string `json:"url"`
	}
	if len(rawData) > 0 && string(rawData) != "null" {
		if err := json.Unmarshal(rawData, &out); err != nil {
			return RealtimeEndpoint{}, err
		}
	}
	wsURL := firstNonEmptyString(out.WebsocketURL, out.WebsocketURLCamel, out.WSURL, out.URL)
	if wsURL == "" {
		return RealtimeEndpoint{}, NewMissingRealtimeEndpointError(botcodec.SafeTopLevelKeys(rawData))
	}
	return NewRealtimeEndpoint(wsURL), nil
}

type (
	flexInt64  = botcodec.FlexInt64
	flexString = botcodec.FlexString
	flexID     = botcodec.FlexID
)

type rawMeetingDetail struct {
	ID               string                  `json:"id"`
	MeetingID        string                  `json:"meeting_id"`
	MeetingNo        string                  `json:"meeting_no"`
	Topic            string                  `json:"topic"`
	Status           flexInt64               `json:"status"`
	StartTime        flexInt64               `json:"start_time"`
	EndTime          flexInt64               `json:"end_time"`
	ParticipantCount flexInt64               `json:"participant_count"`
	Participants     []rawMeetingParticipant `json:"participants"`
}

type rawMeetingParticipant struct {
	ID             flexID    `json:"id"`
	OpenID         string    `json:"open_id"`
	UserName       string    `json:"user_name"`
	Name           string    `json:"name"`
	UserType       flexInt64 `json:"user_type"`
	Status         flexInt64 `json:"status"`
	JoinTime       flexInt64 `json:"join_time"`
	FirstJoinTime  flexInt64 `json:"first_join_time"`
	LeaveTime      flexInt64 `json:"leave_time"`
	FinalLeaveTime flexInt64 `json:"final_leave_time"`
}

func (p rawMeetingParticipant) openID() string { return firstNonEmptyString(p.ID.String(), p.OpenID) }

type rawMeetingUser struct {
	ID       flexID `json:"id"`
	OpenID   string `json:"open_id"`
	UserName string `json:"user_name"`
	Name     string `json:"name"`
}

func (u rawMeetingUser) openID() string { return firstNonEmptyString(u.ID.String(), u.OpenID) }

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func firstNonZeroInt64(values ...int64) int64 {
	for _, v := range values {
		if v != 0 {
			return v
		}
	}
	return 0
}
