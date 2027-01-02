package syncsucc

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
)

func mentionRule() Rule {
	return NewRule(capabilitywire.SuccessorDecl{
		Capability: "lark.bot", Point: "channel", ExtensionID: "lark", ContributionID: channel.Feishu,
	})
}

func channelManifestBytes(id, channelID string, list []string) []byte {
	item := map[string]any{
		"id": channelID, "name": "Chat", "kind": "im", "capabilities": map[string]any{},
	}
	if list != nil {
		item["accepts_mentions_from"] = list
	}
	m := map[string]any{
		"manifest_version": 1, "id": id, "name": "Lark", "version": "0.1.0",
		"engines": map[string]any{"persona": ">=209901010000", "extension_protocol": 1},
		"runtime": map[string]any{
			"command": map[string]string{"linux-amd64": "lark"}, "rpc": "stdio",
		},
		"activation_events": []string{"on_startup"},
		"contributes":       map[string]any{"channel": []any{item}},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return raw
}

// addBuiltinManifest installs a verified builtin-source package (SourceBuiltin passes
// VerifiedSource) with one channel contribution.
func addBuiltinManifest(t *testing.T, reg *extension.Registry, id, channelID string, list []string) {
	t.Helper()
	raw := channelManifestBytes(id, channelID, list)
	m, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddBuiltin(m, dir, true); err != nil {
		t.Fatal(err)
	}
}

func mentionRegistry(t *testing.T, channelID string, list []string) *extension.Registry {
	t.Helper()
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	addBuiltinManifest(t, reg, "lark", channelID, list)
	return reg
}

func mentionStore(owner capabilitywire.Owner, ext string) *fakeOwnerStore {
	return &fakeOwnerStore{owner: owner, gen: 2, ext: ext}
}

func TestChannelMentionsFromBuiltinHolder(t *testing.T) {
	rule := mentionRule()
	store := &fakeOwnerStore{owner: capabilitywire.OwnerBuiltin, gen: 1}
	called := ""
	builtin := func(id string) []string { called = id; return []string{"larkx"} }

	got := rule.ChannelMentionsFrom(context.Background(), store, channel.Feishu, nil, builtin)
	if !reflect.DeepEqual(got, []string{"larkx"}) {
		t.Fatalf("builtin holder list = %v", got)
	}
	if called != channel.Feishu {
		t.Fatalf("builtin fallback queried for %q", called)
	}

	// A channel without a successor declaration uses the built-in list without a tenure read.
	got = rule.ChannelMentionsFrom(context.Background(), store, "other-channel", nil, builtin)
	if !reflect.DeepEqual(got, []string{"larkx"}) {
		t.Fatalf("ordinary channel list = %v", got)
	}
}

func TestChannelMentionsFromExtensionHolder(t *testing.T) {
	rule := mentionRule()
	reg := mentionRegistry(t, channel.Feishu, []string{"larkx", "other-ext"})
	store := mentionStore(capabilitywire.OwnerExtension, "lark")

	got := rule.ChannelMentionsFrom(context.Background(), store, channel.Feishu, reg,
		func(string) []string { return nil })
	if !reflect.DeepEqual(got, []string{"larkx", "other-ext"}) {
		t.Fatalf("extension holder list = %v, want its installed manifest", got)
	}
	// The returned slice is a copy, not the manifest's backing array.
	got[0] = "mutated"
	again := rule.ChannelMentionsFrom(context.Background(), store, channel.Feishu, reg,
		func(string) []string { return nil })
	if again[0] != "larkx" {
		t.Fatalf("returned slice aliased the manifest: %v", again)
	}
}

// Every non-builtin or untrusted state must fail closed, never fall back to the built-in list.
func TestChannelMentionsFromFailsClosed(t *testing.T) {
	rule := mentionRule()
	reg := mentionRegistry(t, channel.Feishu, []string{"larkx"})
	builtinCalled := false
	builtin := func(string) []string { builtinCalled = true; return []string{"larkx"} }

	cases := map[string]*fakeOwnerStore{
		"extension owner without id": {owner: capabilitywire.OwnerExtension, gen: 2, ext: ""},
		"unknown owner":              {owner: capabilitywire.Owner("other"), gen: 2, ext: "lark"},
		"unreadable tenure":          {unread: true},
	}
	for name, store := range cases {
		builtinCalled = false
		if got := rule.ChannelMentionsFrom(context.Background(), store, channel.Feishu, reg, builtin); len(got) != 0 {
			t.Fatalf("%s: expected no list, got %v", name, got)
		}
		if builtinCalled {
			t.Fatalf("%s: must not use the built-in fallback", name)
		}
	}

	// nil registry cannot authorize an extension owner.
	store := mentionStore(capabilitywire.OwnerExtension, "lark")
	if got := rule.ChannelMentionsFrom(context.Background(), store, channel.Feishu, nil, builtin); len(got) != 0 {
		t.Fatalf("nil registry must fail closed, got %v", got)
	}

	// The saved extension must match the verified successor declaration; a verified package with a
	// different id is refused even though it is installed.
	otherReg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	addBuiltinManifest(t, otherReg, "other", channel.Feishu, []string{"larkx"})
	otherStore := mentionStore(capabilitywire.OwnerExtension, "other")
	if got := rule.ChannelMentionsFrom(context.Background(), otherStore, channel.Feishu, otherReg, builtin); len(got) != 0 {
		t.Fatalf("undeclared successor id must fail closed, got %v", got)
	}

	// The declared extension is installed and verified but contributes a different channel.
	missingChannelReg := mentionRegistry(t, "larkx", []string{"larkx"})
	larkStore := mentionStore(capabilitywire.OwnerExtension, "lark")
	if got := rule.ChannelMentionsFrom(context.Background(), larkStore, channel.Feishu, missingChannelReg, builtin); len(got) != 0 {
		t.Fatalf("package not contributing feishu must fail closed, got %v", got)
	}
}

// An unverified package (hub-json source) and an attached Remote program are never the verified
// local successor, so the extension tenure cannot read its manifest list.
func TestChannelMentionsFromRejectsUnverifiedAndRemotePackages(t *testing.T) {
	rule := mentionRule()
	store := mentionStore(capabilitywire.OwnerExtension, "lark")
	builtin := func(string) []string { return []string{"larkx"} }

	// Unverified hub-json provenance.
	unverified := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	raw := channelManifestBytes("lark", channel.Feishu, []string{"larkx"})
	m, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := unverified.AddHubJSON(m, nil, true); err != nil {
		t.Fatal(err)
	}
	if got := rule.ChannelMentionsFrom(context.Background(), store, channel.Feishu, unverified, builtin); len(got) != 0 {
		t.Fatalf("unverified hub-json package must be refused, got %v", got)
	}

	// A verified builtin package that is then only attached as a Remote program.
	reg := mentionRegistry(t, channel.Feishu, []string{"larkx"})
	p := reg.GetExact("lark")
	if p == nil {
		t.Fatal("builtin record missing")
	}
	p.Record.Remote = &extension.Remote{RPCSocket: "/socket/external"}
	if got := rule.ChannelMentionsFrom(context.Background(), store, channel.Feishu, reg, builtin); len(got) != 0 {
		t.Fatalf("Remote external-program install must be refused, got %v", got)
	}
}
