// Package larkcommentwire carries Feishu document-comment data between the bot manager
// and the Lark transport.
//
//persona:layer contract
package larkcommentwire

// EventType is the Drive notification delivered when a comment or reply is added.
const EventType = "drive.notice.comment_add_v1"

// Target identifies one comment thread on a Feishu document.
type Target struct {
	FileToken string `json:"file_token"`
	CommentID string `json:"comment_id"`
}

// Event is the Feishu v2 event body, excluding the envelope.
type Event struct {
	NoticeMeta struct {
		FileType   string      `json:"file_type"`
		FileToken  string      `json:"file_token"`
		FromUserID eventUserID `json:"from_user_id"`
		ToUserID   eventUserID `json:"to_user_id"`
		NoticeType string      `json:"notice_type"`
	} `json:"notice_meta"`
	CommentID   string `json:"comment_id"`
	ReplyID     string `json:"reply_id"`
	IsMentioned bool   `json:"is_mentioned"`
}

// Comment contains the triggering reply and its quoted passage.
type Comment struct {
	Author string
	Text   string
	Quote  string
}

type eventUserID struct {
	OpenID string `json:"open_id"`
}
