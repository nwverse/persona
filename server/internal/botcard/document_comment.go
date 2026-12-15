package botcard

// EventDocumentComment is the Drive notification delivered when a comment or reply is added.
const EventDocumentComment = "drive.notice.comment_add_v1"

// DocumentCommentTarget identifies one comment thread on a Feishu document.
type DocumentCommentTarget struct {
	FileToken string `json:"file_token"`
	CommentID string `json:"comment_id"`
}

// DocumentCommentEvent is the Feishu v2 event body, excluding the envelope.
type DocumentCommentEvent struct {
	NoticeMeta struct {
		FileType   string `json:"file_type"`
		FileToken  string `json:"file_token"`
		FromUserID UserID `json:"from_user_id"`
		ToUserID   UserID `json:"to_user_id"`
		NoticeType string `json:"notice_type"`
	} `json:"notice_meta"`
	CommentID   string `json:"comment_id"`
	ReplyID     string `json:"reply_id"`
	IsMentioned bool   `json:"is_mentioned"`
}

// DocumentComment contains the triggering reply and its quoted passage.
type DocumentComment struct {
	Author string
	Text   string
	Quote  string
}
