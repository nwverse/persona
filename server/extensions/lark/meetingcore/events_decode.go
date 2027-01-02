package meetingcore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// Share and participant activity action names emitted by ParseMeetingEventsPage.
const (
	ShareStarted      = "started"
	ShareEnded        = "ended"
	ParticipantJoined = "joined"
	ParticipantLeft   = "left"
)

// TranscriptItem is one decoded in-meeting caption sentence from GET /open-apis/vc/v1/bots/events.
type TranscriptItem struct {
	speaker       string
	speakerOpenID string
	text          string
	startTimeMs   int64
	endTimeMs     int64
	sentenceID    string
}

func (t TranscriptItem) Speaker() string       { return t.speaker }
func (t TranscriptItem) SpeakerOpenID() string { return t.speakerOpenID }
func (t TranscriptItem) Text() string          { return t.text }
func (t TranscriptItem) StartTimeMs() int64    { return t.startTimeMs }
func (t TranscriptItem) EndTimeMs() int64      { return t.endTimeMs }
func (t TranscriptItem) SentenceID() string    { return t.sentenceID }

// ChatItem is one decoded in-meeting chat message from GET /open-apis/vc/v1/bots/events.
type ChatItem struct {
	sender       string
	senderOpenID string
	msgType      string
	text         string
	imageKey     string
	fileKey      string
	fileName     string
	links        []string
	timeMs       int64
	messageID    string
}

func (c ChatItem) Sender() string       { return c.sender }
func (c ChatItem) SenderOpenID() string { return c.senderOpenID }
func (c ChatItem) MsgType() string      { return c.msgType }
func (c ChatItem) Text() string         { return c.text }
func (c ChatItem) ImageKey() string     { return c.imageKey }
func (c ChatItem) FileKey() string      { return c.fileKey }
func (c ChatItem) FileName() string     { return c.fileName }
func (c ChatItem) Links() []string      { return c.links }
func (c ChatItem) TimeMs() int64        { return c.timeMs }
func (c ChatItem) MessageID() string    { return c.messageID }

// ShareItem is one decoded magic-share document event from GET /open-apis/vc/v1/bots/events.
type ShareItem struct {
	action         string
	shareID        string
	title          string
	url            string
	objType        string
	fileToken      string
	sharedBy       string
	sharedByOpenID string
	timeMs         int64
}

func (s ShareItem) Action() string         { return s.action }
func (s ShareItem) ShareID() string        { return s.shareID }
func (s ShareItem) Title() string          { return s.title }
func (s ShareItem) URL() string            { return s.url }
func (s ShareItem) ObjType() string        { return s.objType }
func (s ShareItem) FileToken() string      { return s.fileToken }
func (s ShareItem) SharedBy() string       { return s.sharedBy }
func (s ShareItem) SharedByOpenID() string { return s.sharedByOpenID }
func (s ShareItem) TimeMs() int64          { return s.timeMs }

// ParticipantEvent is one decoded participant join or leave event from GET /open-apis/vc/v1/bots/events.
type ParticipantEvent struct {
	action   string
	userName string
	openID   string
	eventID  string
	timeMs   int64
}

func (p ParticipantEvent) Action() string   { return p.action }
func (p ParticipantEvent) UserName() string { return p.userName }
func (p ParticipantEvent) OpenID() string   { return p.openID }
func (p ParticipantEvent) EventID() string  { return p.eventID }
func (p ParticipantEvent) TimeMs() int64    { return p.timeMs }

// EventsPage is one decoded page of in-meeting events from GET /open-apis/vc/v1/bots/events.
type EventsPage struct {
	transcripts  []TranscriptItem
	chats        []ChatItem
	shares       []ShareItem
	participants []ParticipantEvent
	pageToken    string
	hasMore      bool
	ended        bool
}

func (p EventsPage) Transcripts() []TranscriptItem    { return p.transcripts }
func (p EventsPage) Chats() []ChatItem                { return p.chats }
func (p EventsPage) Shares() []ShareItem              { return p.shares }
func (p EventsPage) Participants() []ParticipantEvent { return p.participants }
func (p EventsPage) PageToken() string                { return p.pageToken }
func (p EventsPage) HasMore() bool                    { return p.hasMore }
func (p EventsPage) Ended() bool                      { return p.ended }

type rawMeetingEventPayload struct {
	ActivityEventType      string `json:"activity_event_type"`
	TranscriptReceivedItem []struct {
		Speaker     rawMeetingUser `json:"speaker"`
		Text        string         `json:"text"`
		StartTimeMs flexInt64      `json:"start_time_ms"`
		EndTimeMs   flexInt64      `json:"end_time_ms"`
		SentenceID  string         `json:"sentence_id"`
	} `json:"transcript_received_items"`
	ChatReceivedItems []struct {
		Sender      rawMeetingUser `json:"sender"`
		Operator    rawMeetingUser `json:"operator"`
		Text        string         `json:"text"`
		Content     string         `json:"content"`
		Time        flexInt64      `json:"time"`
		TimeMs      flexInt64      `json:"time_ms"`
		CreateTime  flexInt64      `json:"create_time"`
		MsgID       string         `json:"msg_id"`
		MessageID   string         `json:"message_id"`
		ItemID      string         `json:"item_id"`
		MessageType flexString     `json:"message_type"`
		MsgType     flexString     `json:"msg_type"`
		ImageKey    string         `json:"image_key"`
		FileKey     string         `json:"file_key"`
		FileName    string         `json:"file_name"`
		URL         string         `json:"url"`
	} `json:"chat_received_items"`
	MagicShareStartedItems []rawMagicShareItem          `json:"magic_share_started_items"`
	MagicShareEndedItems   []rawMagicShareItem          `json:"magic_share_ended_items"`
	ParticipantJoinedItems []rawParticipantActivityItem `json:"participant_joined_items"`
	ParticipantLeftItems   []rawParticipantActivityItem `json:"participant_left_items"`
}

type rawMagicShareItem struct {
	ShareID    string         `json:"share_id"`
	Title      string         `json:"title"`
	URL        string         `json:"url"`
	ObjType    string         `json:"obj_type"`
	FileToken  string         `json:"file_token"`
	Sharer     rawMeetingUser `json:"sharer"`
	Operator   rawMeetingUser `json:"operator"`
	User       rawMeetingUser `json:"user"`
	StartTime  flexInt64      `json:"start_time"`
	EndTime    flexInt64      `json:"end_time"`
	CreateTime flexInt64      `json:"create_time"`
	Time       flexInt64      `json:"time"`
	TimeMs     flexInt64      `json:"time_ms"`
	ShareDoc   struct {
		Title     string `json:"title"`
		URL       string `json:"url"`
		ObjType   string `json:"obj_type"`
		Type      string `json:"type"`
		FileToken string `json:"file_token"`
		Token     string `json:"token"`
	} `json:"share_doc"`
}

type rawParticipantActivityItem struct {
	Participant rawMeetingUser `json:"participant"`
	User        rawMeetingUser `json:"user"`
	ID          flexID         `json:"id"`
	UserName    string         `json:"user_name"`
	EventID     string         `json:"event_id"`
	ItemID      string         `json:"item_id"`
	TimeMs      flexInt64      `json:"time_ms"`
	Time        flexInt64      `json:"time"`
	CreateTime  flexInt64      `json:"create_time"`
	JoinTime    flexInt64      `json:"join_time"`
	LeaveTime   flexInt64      `json:"leave_time"`
}

func (p rawMeetingEventPayload) hasItems() bool {
	return len(p.TranscriptReceivedItem) > 0 || len(p.ChatReceivedItems) > 0 ||
		len(p.MagicShareStartedItems) > 0 || len(p.MagicShareEndedItems) > 0 ||
		len(p.ParticipantJoinedItems) > 0 || len(p.ParticipantLeftItems) > 0
}

type rawMeetingEvent struct {
	EventID           string                  `json:"event_id"`
	EventType         string                  `json:"event_type"`
	ActivityEventType string                  `json:"activity_event_type"`
	TimeMs            flexInt64               `json:"time_ms"`
	CreateTime        flexInt64               `json:"create_time"`
	Time              flexInt64               `json:"time"`
	Payload           *rawMeetingEventPayload `json:"payload"`
	rawMeetingEventPayload
}

// ParseMeetingEventsPage decodes one data payload from GET /open-apis/vc/v1/bots/events, accepting both
// top-level event_type and documented payload.activity_event_type shapes.
func ParseMeetingEventsPage(raw json.RawMessage) (EventsPage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return EventsPage{}, nil
	}
	var data struct {
		Meeting struct {
			Status flexString `json:"status"`
		} `json:"meeting"`
		Status    flexString        `json:"status"`
		PageToken string            `json:"page_token"`
		HasMore   bool              `json:"has_more"`
		Events    []rawMeetingEvent `json:"events"`
		Items     []rawMeetingEvent `json:"items"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return EventsPage{}, fmt.Errorf("feishu bot events: %w", err)
	}
	events := data.Events
	if len(events) == 0 && len(data.Items) > 0 {
		events = data.Items
	}
	page := EventsPage{
		pageToken: strings.TrimSpace(data.PageToken),
		hasMore:   data.HasMore,
	}
	for _, ev := range events {
		payload := ev.rawMeetingEventPayload
		if ev.Payload != nil && (ev.Payload.hasItems() || ev.Payload.ActivityEventType != "") {
			payload = *ev.Payload
		}
		evType := firstNonEmptyString(payload.ActivityEventType, ev.EventType, ev.ActivityEventType)
		switch evType {
		case "transcript_received":
			for _, it := range payload.TranscriptReceivedItem {
				text := strings.TrimSpace(it.Text)
				if text == "" {
					continue
				}
				page.transcripts = append(page.transcripts, TranscriptItem{
					speaker:       firstNonEmptyString(it.Speaker.UserName, it.Speaker.Name),
					speakerOpenID: it.Speaker.openID(),
					text:          text,
					startTimeMs:   it.StartTimeMs.Int64(),
					endTimeMs:     it.EndTimeMs.Int64(),
					sentenceID:    strings.TrimSpace(it.SentenceID),
				})
			}
		case "chat_received":
			for _, it := range payload.ChatReceivedItems {
				msgType := normalizeChatMsgType(it.MessageType.String(), it.MsgType.String())
				if msgType == "reaction" {
					continue
				}
				parsed := parseMeetingChatPayload(firstNonEmptyString(it.Text, it.Content), it.ImageKey, it.FileKey, it.FileName, it.URL, msgType)
				if parsed.text == "" && parsed.imageKey == "" && parsed.fileKey == "" && len(parsed.links) == 0 {
					continue
				}
				page.chats = append(page.chats, ChatItem{
					sender:       firstNonEmptyString(it.Sender.UserName, it.Sender.Name, it.Operator.UserName, it.Operator.Name),
					senderOpenID: firstNonEmptyString(it.Sender.openID(), it.Operator.openID()),
					msgType:      parsed.msgType,
					text:         parsed.text,
					imageKey:     parsed.imageKey,
					fileKey:      parsed.fileKey,
					fileName:     parsed.fileName,
					links:        parsed.links,
					timeMs:       firstNonZeroInt64(it.TimeMs.Int64(), it.CreateTime.Int64(), it.Time.Int64()),
					messageID:    firstNonEmptyString(it.MsgID, it.MessageID, it.ItemID),
				})
			}
		case "magic_share_started":
			for _, it := range payload.MagicShareStartedItems {
				shareURL := firstNonEmptyString(it.ShareDoc.URL, it.URL)
				if shareURL == "" {
					continue
				}
				page.shares = append(page.shares, decodeShareItem(ShareStarted, shareURL, it, it.StartTime.Int64()))
			}
		case "magic_share_ended":
			for _, it := range payload.MagicShareEndedItems {
				shareURL := firstNonEmptyString(it.ShareDoc.URL, it.URL)
				if shareURL == "" && strings.TrimSpace(it.ShareID) == "" {
					continue
				}
				page.shares = append(page.shares, decodeShareItem(ShareEnded, shareURL, it, it.EndTime.Int64()))
			}
		case "participant_joined":
			for _, it := range payload.ParticipantJoinedItems {
				if pe, ok := decodeParticipantEvent(ParticipantJoined, ev, it, it.JoinTime.Int64()); ok {
					page.participants = append(page.participants, pe)
				}
			}
		case "participant_left":
			for _, it := range payload.ParticipantLeftItems {
				if pe, ok := decodeParticipantEvent(ParticipantLeft, ev, it, it.LeaveTime.Int64()); ok {
					page.participants = append(page.participants, pe)
				}
			}
		case "participant_meeting_ended", "meeting_ended":
			page.ended = true
		}
	}
	if status := firstNonEmptyString(data.Meeting.Status.String(), data.Status.String()); IsEndedStatus(status) {
		page.ended = true
	}
	return page, nil
}

func decodeShareItem(action, shareURL string, it rawMagicShareItem, edgeTime int64) ShareItem {
	return ShareItem{
		action:         action,
		shareID:        strings.TrimSpace(it.ShareID),
		title:          firstNonEmptyString(it.ShareDoc.Title, it.Title),
		url:            shareURL,
		objType:        strings.ToLower(firstNonEmptyString(it.ShareDoc.ObjType, it.ShareDoc.Type, it.ObjType)),
		fileToken:      firstNonEmptyString(it.ShareDoc.FileToken, it.ShareDoc.Token, it.FileToken),
		sharedBy:       firstNonEmptyString(it.Sharer.UserName, it.Sharer.Name, it.Operator.UserName, it.Operator.Name, it.User.UserName, it.User.Name),
		sharedByOpenID: firstNonEmptyString(it.Sharer.openID(), it.Operator.openID(), it.User.openID()),
		timeMs:         firstNonZeroInt64(it.TimeMs.Int64(), edgeTime, it.CreateTime.Int64(), it.Time.Int64()),
	}
}

func decodeParticipantEvent(action string, ev rawMeetingEvent, it rawParticipantActivityItem, edgeTime int64) (ParticipantEvent, bool) {
	name := firstNonEmptyString(it.Participant.UserName, it.Participant.Name, it.User.UserName, it.User.Name, it.UserName)
	oid := firstNonEmptyString(it.Participant.openID(), it.User.openID(), it.ID.String())
	if name == "" && oid == "" {
		return ParticipantEvent{}, false
	}
	return ParticipantEvent{
		action:   action,
		userName: name,
		openID:   oid,
		eventID:  firstNonEmptyString(it.EventID, it.ItemID, ev.EventID),
		timeMs:   firstNonZeroInt64(it.TimeMs.Int64(), edgeTime, it.CreateTime.Int64(), it.Time.Int64(), ev.TimeMs.Int64(), ev.CreateTime.Int64(), ev.Time.Int64()),
	}, true
}

// IsEndedStatus reports whether a status string returned by bots/events unambiguously indicates the meeting has ended.
func IsEndedStatus(status string) bool {
	trimmed := strings.TrimSpace(status)
	if trimmed == "" {
		return false
	}
	if trimmed == "3" {
		return true
	}
	tokens := statusTokens(trimmed)
	for i, tok := range tokens {
		switch tok {
		case "ongoing", "start", "started", "starting", "active", "join", "joining", "joined",
			"calling", "ringing", "live", "running", "pending":
			return false
		case "in":
			if i+1 < len(tokens) && tokens[i+1] == "meeting" {
				return false
			}
		}
	}
	for i, tok := range tokens {
		switch tok {
		case "ended", "finished", "finish", "over", "closed", "end":
			if !isNegatedEndedToken(tokens, i) {
				return true
			}
		}
	}
	return false
}

func isNegatedEndedToken(tokens []string, idx int) bool {
	if idx <= 0 {
		return false
	}
	switch tokens[idx-1] {
	case "not", "no", "never", "non":
		return true
	case "yet":
		return idx >= 2 && tokens[idx-2] == "not"
	}
	return false
}

func statusTokens(s string) []string {
	runes := []rune(s)
	var out []string
	start := -1
	flush := func(end int) {
		if start >= 0 && start < end {
			out = append(out, strings.ToLower(string(runes[start:end])))
		}
		start = -1
	}
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush(i)
			continue
		}
		if start < 0 {
			start = i
			continue
		}
		prev := runes[i-1]
		isBoundary := (unicode.IsLower(prev) && unicode.IsUpper(r)) ||
			(unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(runes) && unicode.IsLower(runes[i+1])) ||
			(unicode.IsDigit(prev) != unicode.IsDigit(r))
		if isBoundary {
			flush(i)
			start = i
		}
	}
	flush(len(runes))
	return out
}

// IsMeetingEndedMessage reports whether an Open Platform error message states that the meeting has ended.
func IsMeetingEndedMessage(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "meeting has ended") || strings.Contains(msg, "会议已结束") // i18n-ignore: third-party Feishu error text
}
