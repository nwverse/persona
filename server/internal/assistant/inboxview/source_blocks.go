package inboxview

import (
	"bytes"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// SourceBlocks are the stored source-specific records a migrated connector can refresh.
type SourceBlocks struct {
	Lark   *assistantwire.InboxLark
	Doc    *assistantwire.InboxDoc
	Moment *assistantwire.InboxMoment
}

// Decode reads the blocks in an incoming thing, keeping the stored chat's start position.
func (old SourceBlocks) Decode(x *connector.ThingExtra) SourceBlocks {
	var next SourceBlocks
	if len(x.Lark) > 0 && json.Unmarshal(x.Lark, &next.Lark) == nil && next.Lark != nil && old.Lark != nil && old.Lark.StartPosition != "" {
		next.Lark.StartPosition = old.Lark.StartPosition
	}
	if len(x.Doc) > 0 {
		_ = json.Unmarshal(x.Doc, &next.Doc)
	}
	if len(x.Moment) > 0 {
		_ = json.Unmarshal(x.Moment, &next.Moment)
	}
	return next
}

// Differs compares the incoming blocks with the stored ones as their JSON would.
// The common case of unchanged fields skips encoding.
func (old SourceBlocks) Differs(x *connector.ThingExtra) bool {
	next := old.Decode(x)
	if sameLark(old.Lark, next.Lark) && sameDoc(old.Doc, next.Doc) && sameMoment(old.Moment, next.Moment) {
		return false
	}
	enc := func(b SourceBlocks) []byte {
		raw, _ := json.Marshal([]any{b.Lark, b.Doc, b.Moment})
		return raw
	}
	return !bytes.Equal(enc(old), enc(next))
}

// AppendThread appends the migrated connector's thread key for the stored blocks.
func (s SourceBlocks) AppendThread(b []byte, itemID string) []byte {
	var larkAcc, docAcc int
	var larkFeed, docNotice, momentPost string
	if s.Lark != nil {
		larkAcc, larkFeed = s.Lark.AccountID, s.Lark.FeedID
	}
	if s.Doc != nil {
		docAcc, docNotice = s.Doc.AccountID, s.Doc.NoticeID
	}
	if s.Moment != nil {
		momentPost = s.Moment.PostID
	}
	return AppendMigratedThread(b, s.Lark != nil, larkAcc, larkFeed, s.Doc != nil, docAcc, docNotice, itemID, s.Moment != nil, momentPost)
}

// AppendKey appends the source-qualified thread key used to index migrated rows.
func (s SourceBlocks) AppendKey(b []byte, source, itemID string) []byte {
	return s.AppendThread(append(append(b, source...), 0), itemID)
}

// sameLark, sameDoc and sameMoment say two blocks hold the same values, so their JSON is the same. They can say
// false of two whose JSON is the same all the same (a nil list and an empty one, a time on two zones' clocks, invalid
// UTF-8): Differs then compares the JSON. A field added to a block's types is compared here too
// (TestBlocksDifferAsJSON finds one left out).
func sameLark(a, b *assistantwire.InboxLark) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameDoc(a, b *assistantwire.InboxDoc) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.URL == b.URL && a.Link == b.Link && a.Type == b.Type && a.Notice == b.Notice && a.NoticeID == b.NoticeID && a.AccountID == b.AccountID && a.Quote == b.Quote &&
		a.Error == b.Error && SameJSONTime(a.ReadAt, b.ReadAt) && (a.Reply == nil) == (b.Reply == nil) &&
		(a.Reply == nil || *a.Reply == *b.Reply) && sameList(a.Rows, b.Rows, sameRow)
}

func sameRow(a, b *assistantwire.DocRow) bool {
	return a.Ref == b.Ref && a.Table == b.Table && a.Title == b.Title && sameValues(a.Fields, b.Fields) &&
		sameList(a.Status, b.Status, func(a, b *assistantwire.DocStatus) bool {
			return a.Field == b.Field && a.Name == b.Name && a.Value == b.Value && sameValues(a.Options, b.Options)
		})
}

func sameMoment(a, b *assistantwire.InboxMoment) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.PostID == b.PostID && a.Notice == b.Notice && a.ReplyTo == b.ReplyTo && a.MyPost == b.MyPost &&
		a.PostText == b.PostText && a.Anonymous == b.Anonymous && sameValues(a.Notices, b.Notices) &&
		SameJSONTime(a.ReadAt, b.ReadAt)
}

// SameJSONTime reports whether the timestamps represent the same instant at the same zone offset.
func SameJSONTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	_, ao := a.Zone()
	_, bo := b.Zone()
	return a.Equal(*b) && ao == bo
}

// sameValues and sameList: lists of the same elements, both nil or neither.
func sameValues[T comparable](a, b []T) bool {
	return (a == nil) == (b == nil) && slices.Equal(a, b)
}

func sameList[T any](a, b []T, same func(a, b *T) bool) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	for i := range a {
		if !same(&a[i], &b[i]) {
			return false
		}
	}
	return true
}
