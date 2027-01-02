package syncsucc

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
)

// installedChat is one installed package the holder gate may meet, with what its manifest declares.
type installedChat struct {
	id, provenance, channelID string
	trusted                   []string
	reg                       *extension.Registry
}

// installedChats are the packages of every provenance, for the declared successor and a stranger, that contribute the
// reserved channel or another one, with and without a trust list. "none" has no package, "no registry" no registry.
func installedChats(t *testing.T) []installedChat {
	t.Helper()
	all := []installedChat{{provenance: "no registry"},
		{provenance: "none", reg: extension.NewRegistry(t.TempDir(), nil, nil, 0)}}
	for _, id := range []string{"lark", "stranger"} {
		for _, provenance := range []string{"verified", "unverified", "attached"} {
			for _, channelID := range []string{channel.Feishu, "examplechat"} {
				for _, trusted := range [][]string{nil, {"from-extension"}} {
					reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
					switch provenance {
					case "unverified":
						m, err := extension.Parse(channelManifestBytes(id, channelID, trusted))
						if err != nil {
							t.Fatal(err)
						}
						if err := reg.AddHubJSON(m, nil, true); err != nil {
							t.Fatal(err)
						}
					default:
						addBuiltinManifest(t, reg, id, channelID, trusted)
						if provenance == "attached" {
							reg.GetExact(id).Record.Remote = &extension.Remote{RPCSocket: "/socket/external"}
						}
					}
					all = append(all, installedChat{id, provenance, channelID, trusted, reg})
				}
			}
		}
	}
	return all
}

// checkHolder compares the gate with the rule stated on TestChannelMentionsFromProperty for one state.
func checkHolder(t rapid.TB, rule Rule, store *fakeOwnerStore, channelID string, p installedChat, builtinLists map[string][]string) {
	t.Helper()
	var want []string
	usesBuiltin, verified := false, false
	switch {
	case channelID != channel.Feishu:
		usesBuiltin, want = true, builtinLists[channelID]
	case store.unread:
	case store.owner == capabilitywire.OwnerBuiltin:
		usesBuiltin, want = true, builtinLists[channelID]
	case store.owner == capabilitywire.OwnerExtension && store.ext == "lark" && p.id == "lark" &&
		p.provenance == "verified" && p.channelID == channelID:
		verified, want = true, p.trusted
	}
	state := fmt.Sprintf("channel %q held by %q %q (unreadable %v), package %s %q with %q", channelID, store.owner,
		store.ext, store.unread, p.provenance, p.id, p.channelID)

	var asked []string
	got := rule.ChannelMentionsFrom(context.Background(), store, channelID, p.reg, func(id string) []string {
		asked = append(asked, id)
		return builtinLists[id]
	})
	if !slices.Equal(got, want) {
		t.Fatalf("%s: trusts %q, want %q", state, got, want)
	}
	if usesBuiltin && !slices.Equal(asked, []string{channelID}) || !usesBuiltin && len(asked) != 0 {
		t.Fatalf("%s: asked for the built-in list of %q", state, asked)
	}
	// A build without the built-in module has no list to fall back to, whoever holds the channel.
	if got := rule.ChannelMentionsFrom(context.Background(), store, channelID, p.reg, nil); !verified && len(got) != 0 {
		t.Fatalf("%s: trusts %q without a built-in list", state, got)
	}
}

// A reserved channel uses the built-in list only under a readable built-in tenure, and an extension's list only when the
// saved holder is the declared successor, installed here from a verified package that contributes the channel. Every
// other state trusts nobody and does not even ask for the built-in list. An ordinary channel has no tenure: the
// built-in list is the only one, and it names nobody for a channel that is not built in.
func TestChannelMentionsFromProperty(t *testing.T) {
	rule, packages := mentionRule(), installedChats(t)
	builtinLists := map[string][]string{channel.Feishu: {"from-builtin"}, "builtinchat": {"from-builtin"}}
	rapid.Check(t, func(rt *rapid.T) {
		channelID := rapid.OneOf(rapid.Just(channel.Feishu), rapid.Just(channel.Feishu),
			rapid.SampledFrom([]string{"", "builtinchat", "examplechat", "Feishu", "feishu "}),
			rapid.StringMatching(`[a-z][a-z0-9_]{0,31}`)).Draw(rt, "channel")
		store := mentionStore(capabilitywire.OwnerExtension, "lark")
		if !rapid.Bool().Draw(rt, "successor holds") {
			store = &fakeOwnerStore{
				owner: capabilitywire.Owner(rapid.OneOf(
					rapid.SampledFrom([]string{"extension", "extension", "builtin", "", "Extension", "builtin ", "unknown"}),
					rapid.String()).Draw(rt, "owner")),
				gen:    rapid.Int64Range(0, 3).Draw(rt, "generation"),
				ext:    rapid.SampledFrom([]string{"lark", "stranger", "", "Lark", "lark "}).Draw(rt, "saved extension"),
				unread: rapid.IntRange(0, 3).Draw(rt, "unreadable") == 0,
			}
		}
		// Every kind of package meets every drawn tenure: a wrong package is rare enough to be missed when it is drawn.
		for _, p := range packages {
			checkHolder(rt, rule, store, channelID, p, builtinLists)
		}
	})
}

// States that a gate with one check dropped lets through: each check has one here.
func TestChannelMentionsFromRegressions(t *testing.T) {
	rule, packages := mentionRule(), installedChats(t)
	find := func(id, provenance, channelID string) *extension.Registry {
		for _, p := range packages {
			if p.id == id && p.provenance == provenance && p.channelID == channelID && p.trusted != nil {
				return p.reg
			}
		}
		t.Fatalf("no package %s %s %s", id, provenance, channelID)
		return nil
	}
	lark := find("lark", "verified", channel.Feishu)
	for name, tc := range map[string]struct {
		store *fakeOwnerStore
		reg   *extension.Registry
	}{
		"empty owner":                   {&fakeOwnerStore{ext: "lark"}, lark},
		"owner in another case":         {&fakeOwnerStore{owner: "Extension", ext: "lark"}, lark},
		"holder in another case":        {mentionStore(capabilitywire.OwnerExtension, "Lark"), lark},
		"stranger saved, lark here":     {mentionStore(capabilitywire.OwnerExtension, "stranger"), lark},
		"stranger saved and installed":  {mentionStore(capabilitywire.OwnerExtension, "stranger"), find("stranger", "verified", channel.Feishu)},
		"successor from hub.json":       {mentionStore(capabilitywire.OwnerExtension, "lark"), find("lark", "unverified", channel.Feishu)},
		"successor attached":            {mentionStore(capabilitywire.OwnerExtension, "lark"), find("lark", "attached", channel.Feishu)},
		"successor without the channel": {mentionStore(capabilitywire.OwnerExtension, "lark"), find("lark", "verified", "examplechat")},
		"unreadable builtin tenure":     {&fakeOwnerStore{owner: capabilitywire.OwnerBuiltin, unread: true}, lark},
	} {
		t.Run(name, func(t *testing.T) {
			got := rule.ChannelMentionsFrom(context.Background(), tc.store, channel.Feishu, tc.reg, func(string) []string {
				t.Error("asked for the built-in list")
				return []string{"from-builtin"}
			})
			if len(got) != 0 {
				t.Fatalf("trusts %q", got)
			}
		})
	}
}
