package organize_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/organize"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

var errMuteStoreDown = errors.New("mute store unavailable")

type muteStore struct {
	platformtest.MemStore
	fail bool
}

func (s *muteStore) PutSetting(ctx context.Context, key string, v any) error {
	if s.fail && key == ledger.MutesKey {
		return errMuteStoreDown
	}
	return s.MemStore.PutSetting(ctx, key, v)
}

// These requests need the real rule store and source directory, with no items or model.
type muteHost struct {
	organize.Host
	ledger.Flows
	ledger.After
	st    *muteStore
	book  *ledger.Book
	names *source.Directory
}

func (h *muteHost) Store() platform.Store           { return h.st }
func (h *muteHost) Ready(ctx context.Context) error { return h.book.Ready(ctx) }
func (h *muteHost) SourceName(id string) string     { return h.names.Name(h.Lang(), id) }
func (*muteHost) Now() time.Time                    { return time.Now() }
func (*muteHost) Lang() i18n.Lang                   { return i18n.En }
func (*muteHost) LoadBeside(context.Context) bool   { return true }
func (*muteHost) ItemsLoaded(context.Context)       {}
func (*muteHost) Handoffs(context.Context)          {}
func (*muteHost) RuleVisibility(context.Context, bool) (inboxcontext.RuleVisSnapshot, bool) {
	return inboxcontext.RuleVisSnapshot{}, true
}
func (h *muteHost) Counter() ledger.Counter { return h }
func (*muteHost) Resume(context.Context)    {}
func (*muteHost) Tell()                     {}

func repoOrganizer() (*organize.Organizer, *muteHost) {
	h := &muteHost{st: &muteStore{}, names: source.NewDirectory()}
	h.names.Read(assistantwire.InboxRound{Replay: true, Names: map[string]string{"github": "GitHub"}})
	h.book = ledger.New(h, h, h, nil, nil, nil, h)
	return organize.New(h.book, h, inboxcontext.VisGate{}, nil), h
}

func keptMutes(t *testing.T, st platform.Store) []ledger.InboxMute {
	t.Helper()
	var got []ledger.InboxMute
	ok, err := st.Setting(context.Background(), ledger.MutesKey, &got)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return nil
	}
	return got
}

// Replacing a source's muted repositories while the settings store is down fails atomically: nothing is kept and
// nothing enters memory; the same request after recovery works.
func TestInboxRepoMutesPersistFailure(t *testing.T) {
	org, h := repoOrganizer()
	st := h.st
	ctx := context.Background()

	p := assistantwire.InboxRepoMutes{Source: "github", Set: true, Repos: []string{"example-org/repo-a"}}

	st.fail = true
	if _, err := org.InboxRepoMutes(ctx, p); !errors.Is(err, errMuteStoreDown) {
		t.Fatalf("repo mutes with the store down: %v", err)
	}
	if got := len(org.ListedMutes()); got != 0 {
		t.Fatalf("the failed request left %d mutes in memory", got)
	}
	if got := keptMutes(t, st); len(got) != 0 {
		t.Fatalf("the failed request kept %+v", got)
	}

	st.fail = false
	repos, err := org.InboxRepoMutes(ctx, p)
	if err != nil || !slices.Equal(repos, []string{"example-org/repo-a"}) {
		t.Fatalf("retry: %v %v", repos, err)
	}
	if got := keptMutes(t, st); len(got) != 1 {
		t.Fatalf("the retry kept %+v", got)
	}
}

// A source's muted repositories (GitHub's page lists and sets them as its muted_repos): set replaces them (the others
// unmuted), add only adds (the ones its options kept before, moved over), a repository needs its owner.
func TestInboxRepoMutes(t *testing.T) {
	org, _ := repoOrganizer()
	ctx := context.Background()

	if repos, err := org.InboxRepoMutes(ctx, assistantwire.InboxRepoMutes{Source: "github", Set: true, Add: true, Repos: []string{"Example-Org/Old-Site"}}); err != nil ||
		!slices.Equal(repos, []string{"Example-Org/Old-Site"}) {
		t.Fatalf("moved: %v %v", repos, err)
	}
	if got := org.ListedMutes(); len(got) != 1 || got[0].Value != "example-org/old-site" || got[0].SourceName != "GitHub" || got[0].Tag != connector.TagRepo {
		t.Fatalf("mutes %+v", got)
	}
	if repos, _ := org.InboxRepoMutes(ctx, assistantwire.InboxRepoMutes{Source: "github", Set: true, Add: true, Repos: []string{"example-org/old-site"}}); len(repos) != 1 {
		t.Fatalf("moved again: %v", repos)
	}
	if repos, err := org.InboxRepoMutes(ctx, assistantwire.InboxRepoMutes{Source: "github", Set: true, Repos: []string{"example-org/new"}}); err != nil ||
		!slices.Equal(repos, []string{"example-org/new"}) {
		t.Fatalf("set: %v %v", repos, err)
	}
	if _, err := org.InboxRepoMutes(ctx, assistantwire.InboxRepoMutes{Source: "github", Set: true, Repos: []string{"nope"}}); err == nil {
		t.Fatal("a repository without its owner was taken")
	}
	if repos, _ := org.InboxRepoMutes(ctx, assistantwire.InboxRepoMutes{Source: "github"}); !slices.Equal(repos, []string{"example-org/new"}) {
		t.Fatalf("listed: %v", repos)
	}
}

// The Inbox Sources pages read a source's mutes and unmute one through the bus, as the Muted list does.
func TestInboxSourceMutes(t *testing.T) {
	org, h := repoOrganizer()
	ctx := context.Background()
	if err := h.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	m, _, err := h.book.AddMute(ctx, ledger.InboxMute{Source: "mail", Tag: connector.TagSender, Value: "shop@example.com", Name: "Shop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.book.AddMute(ctx, ledger.InboxMute{Source: "github", Tag: connector.TagRepo, Value: "example/site", Name: "example/site"}); err != nil {
		t.Fatal(err)
	}
	mail, err := org.InboxSourceMutes(ctx, "mail")
	if err != nil || len(mail) != 1 || mail[0].ID != m.ID || mail[0].Name != "Shop" {
		t.Fatalf("mail's mutes: %+v %v", mail, err)
	}
	if all, _ := org.InboxSourceMutes(ctx, ""); len(all) != 2 {
		t.Errorf("every source's: %+v", all)
	}
	if err := org.InboxUnmute(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if mail, _ := org.InboxSourceMutes(ctx, "mail"); len(mail) != 0 {
		t.Errorf("unmuted, still: %+v", mail)
	}
}
