package kbsent

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGitHubAuthorTypeAgentOnBehalfRequiresPlatformLedger(t *testing.T) {
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	chat := &kb.Chat{Source: "github", SourceID: "example-org/example-repo#42"}

	messages := []kb.DayMessage{
		{N: 1, Text: "12:00 alice: Model posted this comment", AuthorType: kbwire.SourceAuthorHuman},
		{N: 2, Text: "12:01 alice: Model posted this review", AuthorType: kbwire.SourceAuthorHuman},
		{N: 3, Text: "12:02 alice: Owner posted manually via inbox", AuthorType: kbwire.SourceAuthorHuman},
		{N: 4, Text: "12:03 alice: Owner posted directly on GitHub", AuthorType: kbwire.SourceAuthorHuman},
		{N: 5, Text: "12:04 ci-bot[bot]: CI checks green", AuthorType: kbwire.SourceAuthorBot},
		{N: 6, Text: "12:05 release-app: Automated release note", AuthorType: kbwire.SourceAuthorApp},
		{N: 7, Text: "12:06 legacy-user: Old record without author_type", AuthorType: ""},
	}
	lines := []kbSentLine{
		{message: &messages[0], identity: kb.MessageIdentity{Ref: "c101", Mine: true, AuthorType: kbwire.SourceAuthorHuman}, minute: at, body: kbSentText("Model posted this comment"), mine: true},
		{message: &messages[1], identity: kb.MessageIdentity{Ref: "r202", Mine: true, AuthorType: kbwire.SourceAuthorHuman}, minute: at.Add(time.Minute), body: kbSentText("Model posted this review"), mine: true},
		{message: &messages[2], identity: kb.MessageIdentity{Ref: "c103", Mine: true, AuthorType: kbwire.SourceAuthorHuman}, minute: at.Add(2 * time.Minute), body: kbSentText("Owner posted manually via inbox"), mine: true},
		{message: &messages[3], identity: kb.MessageIdentity{Ref: "c104", Mine: true, AuthorType: kbwire.SourceAuthorHuman}, minute: at.Add(3 * time.Minute), body: kbSentText("Owner posted directly on GitHub"), mine: true},
		{message: &messages[4], identity: kb.MessageIdentity{Ref: "c105", Mine: false, AuthorType: kbwire.SourceAuthorBot}, minute: at.Add(4 * time.Minute), body: kbSentText("CI checks green"), mine: false},
		{message: &messages[5], identity: kb.MessageIdentity{Ref: "c106", Mine: false, AuthorType: kbwire.SourceAuthorApp}, minute: at.Add(5 * time.Minute), body: kbSentText("Automated release note"), mine: false},
		{message: &messages[6], identity: kb.MessageIdentity{Ref: "c107", Mine: false}, minute: at.Add(6 * time.Minute), body: kbSentText("Old record without author_type"), mine: false},
	}

	rows := []connectorwire.SentAsUser{
		{
			ID: 11, At: at.Add(5 * time.Second), Connector: "github", Action: "github_comment",
			Target: json.RawMessage(`{"chat":"example-org/example-repo#42"}`), MessageRef: "101",
			Text: "Model posted this comment", Authored: proto.SentAuthoredModel,
		},
		{
			ID: 12, At: at.Add(65 * time.Second), Connector: "github", Action: "github_review",
			Target: json.RawMessage(`{"chat":"example-org/example-repo#42"}`), MessageRef: "202",
			Text: "Model posted this review", Authored: proto.SentAuthoredModel,
		},
		{
			ID: 13, At: at.Add(125 * time.Second), Connector: "github", Action: "github_comment",
			Target: json.RawMessage(`{"chat":"example-org/example-repo#42"}`), MessageRef: "103",
			Text: "Owner posted manually via inbox", Authored: proto.SentAuthoredOwner,
		},
	}

	kbMarkSent(lines, chat, rows)

	want := []kbwire.SourceAuthorType{
		kbwire.SourceAuthorAgentOnBehalf, // model-authored github_comment in platform ledger
		kbwire.SourceAuthorAgentOnBehalf, // model-authored github_review in platform ledger
		kbwire.SourceAuthorHuman,         // user-authored manual send is NOT agent_on_behalf
		kbwire.SourceAuthorHuman,         // no ledger record stays human
		kbwire.SourceAuthorBot,           // bot stays bot
		kbwire.SourceAuthorApp,           // app stays app
		"",                               // legacy record without metadata stays empty
	}
	for i, w := range want {
		if messages[i].AuthorType != w {
			t.Errorf("messages[%d] (%q) AuthorType = %q, want %q", i, messages[i].Text, messages[i].AuthorType, w)
		}
	}
	if messages[0].SentBy != "assistant" || messages[1].SentBy != "assistant" {
		t.Fatalf("expected SentBy=assistant for agent_on_behalf rows, got %q and %q", messages[0].SentBy, messages[1].SentBy)
	}
	if messages[2].SentBy != "" || messages[3].SentBy != "" {
		t.Fatalf("unexpected SentBy for human rows: %q and %q", messages[2].SentBy, messages[3].SentBy)
	}
}
