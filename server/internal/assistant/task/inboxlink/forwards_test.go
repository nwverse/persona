package inboxlink

import (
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
	for _, f := range NewLinker(b).Forwards("Alice", nil, func(Subject) bool { return true }, nil) {
		got[f.Item().ID] = true
	}
	if len(got) != 1 || !got["ext:mr881-ci"] {
		t.Fatalf("Forwards = %v, want only ext:mr881-ci", got)
	}
}

func forwardMentionPair() (*record.InboxItem, *record.InboxItem) {
	at := time.Unix(1800000000, 0).UTC()
	const body = "Please review the latest report before release."
	makeItem := func(source string) *record.InboxItem {
		return &record.InboxItem{
			ID: source, Source: source, Kind: record.KindMention, Title: "Group", Sender: "Sender",
			Last: source + "-cursor", Preview: body, Context: body, UpdatedAt: at,
			Connector: &assistantwire.InboxConnector{CanReply: true, Tags: []connector.Tag{
				{Key: connector.TagChat, Value: "chat-id", Name: "Group"},
				{Key: connector.TagSender, Value: "sender-id", Name: "Sender"},
			}},
		}
	}
	cli, other := makeItem("larkcli"), makeItem("larkx")
	cli.Context = inboxread.LarkCurrentMessages + "[" + at.Format(time.RFC3339) + "] Sender（@了我）: " + body // i18n-ignore: source marker
	return cli, other
}

func TestForwardMentionPairKeepsAttemptedRow(t *testing.T) {
	cli, other := forwardMentionPair()
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	attempts := map[[2]string]bool{}
	check := func(want ...string) {
		t.Helper()
		var got []string
		for _, f := range NewLinker(b).Forwards("", attempts, func(Subject) bool { return true }, nil) {
			got = append(got, f.Item().ID)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("picked %v, want %v", got, want)
		}
	}
	b.Publish(cli.ID, cli)
	check(cli.ID)
	b.Publish(other.ID, other)
	check(other.ID)
	attempts[[2]string{cli.ID, cli.Last}] = true
	check(cli.ID)
	clear(attempts)
	cli.Agent = &record.InboxAgent{}
	cli.TodoForward = &record.InboxTodoForward{Last: cli.Last, Status: "failed"}
	check(cli.ID)
	cli.Agent, cli.TodoForward = nil, nil
	other.UpdatedAt = cli.UpdatedAt.Add(time.Minute)
	check(cli.ID, other.ID)
}

func TestForwardMentionPairEligibility(t *testing.T) {
	const pr = "https://github.com/example/repo/pull/321"
	idx := NewForwardIndex()
	idx.Add(ForwardTask{id: "task", prURL: pr}, nil, nil)
	for _, mode := range []string{"done", "hidden", "routed", "self", "cliURL", "cliBody", "xURL", "xBody", "permission", "hiddenAfterAttempt", "pendingCLI"} {
		t.Run(mode, func(t *testing.T) {
			cli, other := forwardMentionPair()
			attempts := map[[2]string]bool{}
			want := cli.ID
			switch mode {
			case "cliURL":
				cli.Connector.URL = pr
			case "cliBody":
				cli.Body = pr
			case "xURL":
				other.Connector.URL, want = pr, other.ID
			case "xBody":
				other.Body, want = pr, other.ID
			default:
				cli.Body, other.Body = pr, pr
				switch mode {
				case "done":
					other.DoneAt, other.DoneBy = &other.UpdatedAt, "user"
				case "hidden":
					other.VisibilityExcluded = true
				case "routed":
					other.ExternalRouteOf = other.Last
				case "self":
					other.Connector.Tags = append(other.Connector.Tags, connector.Tag{Key: "self", Value: "true"})
				case "hiddenAfterAttempt":
					other.VisibilityExcluded = true
					other.TodoForward = &record.InboxTodoForward{Last: other.Last, Status: "forwarded"}
					want = ""
				case "pendingCLI":
					attempts[[2]string{cli.ID, cli.Last}] = true
					cli.Body, want = "", ""
				}
			}
			b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
			b.Publish(cli.ID, cli)
			b.Publish(other.ID, other)
			got := NewLinker(b).Forwards("", attempts, func(s Subject) bool {
				m, ok := idx.MatchForward(s, nil)
				return ok && m.TaskID() == "task"
			}, func(id string) bool { return mode != "permission" || id != other.ID })
			if want == "" && len(got) == 0 {
				return
			}
			if len(got) != 1 || got[0].Item().ID != want {
				t.Fatalf("picked %d rows, want only %q", len(got), want)
			}
		})
	}
}

func TestForwardFullCurrentMention(t *testing.T) {
	const pr = "https://github.com/example/repo/pull/321"
	idx := NewForwardIndex()
	idx.Add(ForwardTask{id: "task", prURL: pr}, nil, nil)
	for _, mode := range []string{"xLong", "ordinary", "topic", "quote", "forward", "legacyBlock", "history", "oldQuote", "stale", "collected"} {
		t.Run(mode, func(t *testing.T) {
			_, it := forwardMentionPair()
			it.Preview = strings.Repeat("x", 200)
			current := it.Preview + "x " + pr
			it.Context = "Sender: " + current
			want := true
			switch mode {
			case "xLong":
				// Only the final sender line is available on an older row.
			case "collected":
				it.Preview = strings.Repeat("界", 200) // i18n-ignore: multibyte preview

				it.Context = "Sender（12:00）：" + it.Preview + " " + pr // i18n-ignore: source line
			case "history", "oldQuote", "stale":
				it.Context += "\nSender: " + it.Preview + " new request"
				if mode == "oldQuote" {
					it.KeepNewestText(it.Preview+" new request", true)
				}
				if mode == "stale" {
					it.KeepNewestText(current, true)
					it.Last = "next"
				}
				want = false
			default:
				it.KeepNewestText(mode+" "+current, true)
				it.Context = "Earlier topic: " + pr
				if mode == "topic" {
					it.Connector.Thread = "group:topic"
				}
				if mode == "legacyBlock" {
					it.Source, it.Lark = "connector", &assistantwire.InboxLark{}
				}
			}
			if m, ok := idx.Match(SubjectOf(it), nil); ok != want || ok && m.TaskID() != "task" {
				t.Fatalf("match = %+v, ok = %t, want %t", m, ok, want)
			}
		})
	}
}
