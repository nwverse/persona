package inboxlink

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// Forwards only picks items another person wrote: the owner's name, mail account and self tag, and an explicit sender
// (preferred over an author tag) all mark it as the user's own writing. These rows replace the self-author cases that
// used to run through the root Service tests TestInboxTodoForwardSkipsClosedTodosAndSelfAuthor and
// TestInboxTodoForwardMultiHostMRAndSelfAuthorSemantics.
func TestForwardsSkipsWhatTheOwnerWrote(t *testing.T) {
	items := []*record.InboxItem{
		{ // owner name in the sender
			ID: "github:pr77-self", Source: "github", Kind: "author", Sender: "@alice", Last: "c2",
			Connector: &assistantwire.InboxConnector{URL: "https://github.com/example/repo/pull/77"},
		},
		{ // the owner's own mail account
			ID: "mail:pr77-self", Source: "mail", Kind: record.KindMail, AccountName: "alice@example.com",
			Title: "Re: PR #77", Sender: "Alice <alice@example.com>", Last: "101",
			Mail: &record.InboxMail{AccountID: "m1", From: assistantwire.MailAddress{Name: "Alice", Email: "alice@example.com"}},
		},
		{ // a self connector tag
			ID: "github:pr77-tag", Source: "github", Kind: "author", Sender: "bot-alias", Last: "c3",
			Connector: &assistantwire.InboxConnector{URL: "https://github.com/example/repo/pull/77",
				Tags: []connector.Tag{{Key: "self", Value: "true"}}},
		},
		{ // explicit CI sender wins over an author tag naming the owner: not the owner's writing
			ID: "ext:mr881-ci", Source: "forge", Kind: "mr_ci", Sender: "Forge CI", Last: "ci:881:2",
			Connector: &assistantwire.InboxConnector{
				URL: "https://git.example.com/team/app/merge_requests/881?tab=pipelines#job-9",
				Tags: []connector.Tag{
					{Key: "sender", Value: "Forge CI"},
					{Key: "author", Value: "alice"},
					{Key: "mr_url", Value: "https://git.example.com/team/app/merge_requests/881"},
				}},
		},
		{ // an explicit sender equal to the owner is self-authored even with an author tag
			ID: "ext:mr881-self", Source: "forge", Kind: "mr_comment", Sender: "alice", Last: "comment:881:self",
			Connector: &assistantwire.InboxConnector{
				URL: "https://git.example.com/team/app/merge_requests/881",
				Tags: []connector.Tag{
					{Key: "sender", Value: "alice"},
					{Key: "author", Value: "alice"},
				}},
		},
	}
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	for _, it := range items {
		b.Publish(it.ID, it)
	}
	got := map[string]bool{}
	for _, f := range NewLinker(b).Forwards("Alice", func(Subject) bool { return true }) {
		got[f.Item().ID] = true
	}
	if len(got) != 1 || !got["ext:mr881-ci"] {
		t.Fatalf("Forwards = %v, want only ext:mr881-ci", got)
	}
}

// A CI failure filed from a pull request's status is delivered by the claim on that status. Forwarding it as well would
// tell the Agent twice; a connector's own notification still goes.
func TestForwardsLeaveClaimedCIFailures(t *testing.T) {
	book := ledger.New(nil, nil, nil, nil, nil, nil, nil)
	for _, it := range []*record.InboxItem{
		{ID: "claimed", Kind: "ci_failed", Last: "pr-ci:1"},
		{ID: "notified", Kind: "ci_failed", Last: "2026-01-02T03:04:05Z"},
	} {
		book.Publish(it.ID, it)
	}
	got := NewLinker(book).Forwards("", func(Subject) bool { return true })
	if len(got) != 1 || got[0].Item().ID != "notified" {
		t.Fatalf("%d items go to the task, want the connector's notification alone", len(got))
	}
}

const forwardPR = "https://github.com/example/repo/pull/321"

// forwardMentionPair is one mention as larkcli and its companion connector report it.
func forwardMentionPair() (cli, other *record.InboxItem) {
	at := time.Unix(1800000000, 0).UTC()
	const body = "Please review the latest report before release."
	row := func(source string) *record.InboxItem {
		return &record.InboxItem{
			ID: source, Source: source, Kind: record.KindMention, Title: "Group", Sender: "Sender",
			Last: source + "-cursor", Preview: body, Context: body, Body: forwardPR, UpdatedAt: at,
			Connector: &assistantwire.InboxConnector{CanReply: true, Tags: []connector.Tag{
				{Key: connector.TagChat, Value: "chat-id", Name: "Group"},
				{Key: connector.TagSender, Value: "sender-id", Name: "Sender"},
			}},
		}
	}
	cli, other = row("larkcli"), row("larkx")
	cli.Context = inboxread.LarkCurrentMessages + "[" + at.Format(time.RFC3339) + "] Sender（@了我）: " + body // i18n-ignore: source marker
	return cli, other
}

// forwardedOnce are the rows a pass sends, each with its task. tried holds item, task and version of earlier sends.
func forwardedOnce(tried map[[3]string]bool, denied string, rows ...*record.InboxItem) map[string]string {
	idx := NewForwardIndex()
	idx.Add(ForwardTask{id: "task", prURL: forwardPR}, nil, nil)
	idx.Add(ForwardTask{id: "second", prURL: forwardPR + "0"}, nil, nil)
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	for _, it := range rows {
		b.Publish(it.ID, it)
	}
	l, to, got := NewLinker(b), map[string]string{}, map[string]string{}
	picked := l.Forwards("", func(s Subject) bool {
		m, ok := idx.MatchForward(s, nil)
		to[s.ID()] = m.TaskID()
		return ok
	})
	for _, f := range l.OncePerMention(picked, denied != "unread receipts", func(id string) string { return to[id] }, func(item, task, last string) bool {
		return tried[[3]string{item, task, last}]
	}, func(id string) bool { return id != denied }) {
		got[f.Item().ID] = to[f.Item().ID]
	}
	return got
}

// One mention goes to one task once, whichever row went first and whatever became of that row since.
func TestForwardMentionOncePerTask(t *testing.T) {
	file := func(it *record.InboxItem) { folder := "Filed"; it.ApplyUserPath(&folder) }
	const cliOnly, otherOnly = "larkcli", "larkx"
	for _, tc := range []struct {
		name   string
		change func(cli, other *record.InboxItem)
		tried  string // the row an earlier pass sent to the task
		denied string
		want   []string
	}{
		{name: "both new", want: []string{otherOnly}},
		{name: "cli sent", tried: cliOnly, want: []string{cliOnly}},
		{name: "cli sent then filed", tried: cliOnly, change: func(cli, _ *record.InboxItem) { file(cli) }, want: []string{cliOnly}},
		{name: "companion sent and cli filed", tried: otherOnly, change: func(cli, _ *record.InboxItem) { file(cli) }, want: []string{otherOnly}},
		{name: "cli filed first", change: func(cli, _ *record.InboxItem) { file(cli) }, want: []string{otherOnly}},
		{name: "cli sent then renamed", tried: cliOnly, change: func(cli, _ *record.InboxItem) {
			cli.Title, cli.TitleBy = "My name", record.TitleByUser
		}, want: []string{cliOnly}},
		{name: "failed attempt", change: func(cli, _ *record.InboxItem) {
			cli.Agent, cli.TodoForward = &record.InboxAgent{}, &record.InboxTodoForward{TodoID: "task", Last: cli.Last, Status: "failed"}
		}, want: []string{cliOnly}},
		{name: "companion sent then hidden", tried: otherOnly, change: func(_, other *record.InboxItem) { other.VisibilityExcluded = true }},
		{name: "cli sent and no longer matching", tried: cliOnly, change: func(cli, _ *record.InboxItem) { cli.Body = "" }},
		{name: "companion done", change: func(_, other *record.InboxItem) { other.DoneAt, other.DoneBy = &other.UpdatedAt, "user" }, want: []string{cliOnly}},
		{name: "companion hidden", change: func(_, other *record.InboxItem) { other.VisibilityExcluded = true }, want: []string{cliOnly}},
		{name: "companion routed", change: func(_, other *record.InboxItem) { other.ExternalRouteOf = other.Last }, want: []string{cliOnly}},
		{name: "companion self", change: func(_, other *record.InboxItem) {
			other.Connector.Tags = append(other.Connector.Tags, connector.Tag{Key: "self", Value: "true"})
		}, want: []string{cliOnly}},
		{name: "only cli matches", change: func(_, other *record.InboxItem) { other.Body = "" }, want: []string{cliOnly}},
		{name: "only companion matches", change: func(cli, _ *record.InboxItem) { cli.Body = "" }, want: []string{otherOnly}},
		{name: "companion denied", denied: otherOnly, want: []string{cliOnly, otherOnly}}, // its own check stops it later
		{name: "receipts unread", denied: "unread receipts"},
		{name: "another minute", change: func(_, other *record.InboxItem) { other.UpdatedAt = other.UpdatedAt.Add(time.Minute) }, want: []string{cliOnly, otherOnly}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli, other := forwardMentionPair()
			if tc.change != nil {
				tc.change(cli, other)
			}
			tried := map[[3]string]bool{}
			if tc.tried != "" {
				tried[[3]string{tc.tried, "task", tc.tried + "-cursor"}] = true
			}
			if got := slices.Sorted(maps.Keys(forwardedOnce(tried, tc.denied, cli, other))); !slices.Equal(got, tc.want) {
				t.Fatalf("sent %v, want %v", got, tc.want)
			}
		})
	}
}

// Two rows of one mention that match different tasks each go to their own.
func TestForwardMentionEachTask(t *testing.T) {
	for _, tried := range []map[[3]string]bool{nil, {{"larkcli", "task", "larkcli-cursor"}: true}} {
		cli, other := forwardMentionPair()
		other.Body = forwardPR + "0"
		want := map[string]string{"larkcli": "task", "larkx": "second"}
		if got := forwardedOnce(tried, "", cli, other); !maps.Equal(got, want) {
			t.Fatalf("sent %v, want %v", got, want)
		}
	}
}

// Only a certain start of the newest message drops the history before it. Without one the whole context counts.
func TestForwardCurrentMention(t *testing.T) {
	x := strings.Repeat("x", 200)
	const header = "Sender（12:00）："                     // i18n-ignore: connector timestamp
	old := "Other（11:00）：" + x + " " + forwardPR + "\n" // i18n-ignore: connector timestamp
	for _, tc := range []struct {
		name, history, header, body string
		change                      func(*record.InboxItem)
		want                        bool
	}{
		{name: "one line", header: header, body: x + " " + forwardPR, want: true},
		{name: "link after a break", header: header, body: x + "\nSee " + forwardPR, want: true},
		{name: "break within the preview", header: header, body: "See below\n" + x + " " + forwardPR, want: true},
		{name: "break after the link", header: header, body: x + " " + forwardPR + "\nThanks", want: true},
		{name: "multibyte", header: header, body: strings.Repeat("界", 200) + "\n" + forwardPR, want: true}, // i18n-ignore: multibyte preview
		{name: "cleaned sender", header: "Sender Team（12:00）：", body: x + "\n" + forwardPR, want: true, // i18n-ignore: connector timestamp
			change: func(it *record.InboxItem) { it.Sender = "Sender:Team" }},
		{name: "marked sender", header: "Sender（@了我）（12:00）：", body: x + "\n" + forwardPR, want: true},        // i18n-ignore: connector marks
		{name: "topic", header: "最新消息：\n" + header, body: x + "\n" + forwardPR, want: true},                   // i18n-ignore: connector heading
		{name: "quotes another message", header: header, body: x + "\nOther（11:00）：" + forwardPR, want: true}, // i18n-ignore: connector timestamp
		{name: "unknown header", header: "Sender (12:00): ", body: x + "\n" + forwardPR, want: true},
		{name: "unknown header with only old link", history: "Other (11:00): " + forwardPR + "\n", header: "Sender (12:00): ", body: x, want: true},
		{name: "merged", history: old, header: header, body: x, want: true, change: func(it *record.InboxItem) { it.MergedFrom = make([]assistantwire.InboxMergeRef, 1) }},
		{name: "old link", history: old, header: header, body: x + "\nfresh"},
		{name: "same sender same minute", history: header + x + " " + forwardPR + "\n", header: header, body: x + " fresh", want: true},
		{name: "whole preview", history: old, header: header, body: x},
		{name: "short", history: old, header: header, body: "Done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, it := forwardMentionPair()
			it.Body, it.Preview = "", string([]rune(tc.body)[:min(200, len([]rune(tc.body)))])
			it.Context = tc.history + tc.header + tc.body
			if tc.change != nil {
				tc.change(it)
			}
			if got := forwardedOnce(nil, "", it); (len(got) == 1) != tc.want {
				t.Fatalf("sent %v, want %t", got, tc.want)
			}
		})
	}
}

// What the sender wrote right before the newest message, up to five minutes apart each, is read with it.
func TestForwardMentionSameTurn(t *testing.T) {
	line := func(sender, at, text string) string { return sender + "（" + at + "）：" + text } // i18n-ignore: connector line
	link := "See " + forwardPR
	for _, tc := range []struct {
		name  string
		lines []string
		want  bool
	}{
		{"two in a row", []string{line("Sender", "05-12 11:58", link)}, true},
		{"three in a row", []string{line("Sender", "05-12 11:56", link), line("Sender", "05-12 11:58", "It is urgent")}, true},
		{"marked", []string{line("Sender（@了我）（提及他人 Other）", "05-12 11:58", link)}, true}, // i18n-ignore: connector marks
		{"link on a later line", []string{line("Sender", "05-12 11:58", "Two things\n"+link)}, true},
		{"another sender between", []string{line("Sender", "05-12 11:58", link), line("Other", "05-12 11:59", "Hello")}, false},
		{"another sender in the same minute", []string{line("Sender", "05-12 12:00", link), line("Other", "05-12 12:00", "Hello")}, false},
		{"another sender only", []string{line("Other", "05-12 11:59", link)}, false},
		{"five minutes", []string{line("Sender", "05-12 11:55", link)}, true},
		{"six minutes", []string{line("Sender", "05-12 11:54", link)}, false},
		{"an hour", []string{line("Sender", "05-12 11:00", link)}, false},
		{"yesterday at this time", []string{line("Sender", "05-11 12:00", link)}, false},
		{"time without a date", []string{line("Sender", "11:00", link)}, true},
		{"unreadable time", []string{line("Sender", "just now", link)}, true},
		{"quotes an older message", []string{line("Sender", "05-12 11:58", link+"\n"+line("Other", "05-12 11:00", "Hello"))}, true},
		{"quotes its own older message", []string{line("Sender", "05-12 11:58", link+"\n"+line("Sender", "05-12 11:00", "Hello"))}, true},
		{"text like a header", []string{line("Sender", "05-12 11:58", link+"\n"+line("Result", "as below", "Done"))}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, it := forwardMentionPair()
			it.Body, it.Preview = "", "Please take a look"
			it.Context = strings.Join(append(tc.lines, line("Sender", "05-12 12:00", it.Preview)), "\n")
			if got := forwardedOnce(nil, "", it); (len(got) == 1) != tc.want {
				t.Fatalf("sent %v, want %t", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name, before, now string
		want              bool
	}{
		{"midnight without a date", "23:58", "00:02", true},
		{"midnight with a date", "05-12 23:58", "05-13 00:02", true},
		{"long before midnight", "05-12 23:00", "05-13 00:02", false},
		{"new year", "12-31 23:58", "01-01 00:02", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, it := forwardMentionPair()
			it.Body, it.Preview = "", "Please take a look"
			it.Context = line("Sender", tc.before, link) + "\n" + line("Sender", tc.now, it.Preview)
			if got := forwardedOnce(nil, "", it); (len(got) == 1) != tc.want {
				t.Fatalf("sent %v, want %t", got, tc.want)
			}
		})
	}
}
