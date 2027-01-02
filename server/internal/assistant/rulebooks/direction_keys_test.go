package rulebooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// seatedStore counts the reads of its seats, which all fail.
type seatedStore struct {
	platform.Store
	reads int
}

var errSeats = errors.New("seats unread")

func (s *seatedStore) Transaction(context.Context, func(pgx.Tx) error) error {
	s.reads++
	return errSeats
}

type seatedHost struct {
	fakeHost
	store *seatedStore
}

func (h seatedHost) Store() platform.Store { return h.store }

// Every reading of the rulebooks asks the seats once, however many roles name a direction, and fails with them; without
// such a role it needs none.
func TestRulebooksAskTheSeatsOnce(t *testing.T) {
	roles := []string{"leader"}
	for i := range 30 {
		roles = append(roles, fmt.Sprintf("leader:team-%d", i))
	}
	book := assistantwire.RulebookConfig{Slug: "team", Title: "Team", Audience: assistantwire.RulebookAudience{Roles: roles}, Writers: assistantwire.RulebookWriters{Roles: roles}}
	raw, err := json.Marshal([]assistantwire.RulebookConfig{book})
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func(*Component) error{
		"shown": func(c *Component) error { _, err := c.GetRulebooks(t.Context()); return err },
		"listed": func(c *Component) error {
			_, _, err := c.Request(t.Context(), assistantwire.MethodAssistantRulebooksList, json.RawMessage(`{}`))
			return err
		},
		"set": func(c *Component) error { _, err := c.SetRulebooks(t.Context(), raw); return err },
	} {
		store := &seatedStore{Store: &platformtest.MemStore{}}
		host := seatedHost{fakeHost{FakeBase: &platformtest.FakeBase{}, installed: true, rulebooks: []assistantwire.RulebookConfig{book}}, store}
		if err := read(New(host, withTestInstalled(func() bool { return true }))); !errors.Is(err, errSeats) || store.reads != 1 {
			t.Errorf("%s: read the seats %d times (%v), want once", name, store.reads, err)
		}
		host.rulebooks = []assistantwire.RulebookConfig{{Slug: "all", Title: "All", Audience: assistantwire.RulebookAudience{Roles: []string{"leader", "main"}}}}
		if store.reads = 0; name != "set" {
			if err := read(New(host, withTestInstalled(func() bool { return true }))); err != nil || store.reads != 0 {
				t.Errorf("%s: read the seats %d times (%v) for no direction", name, store.reads, err)
			}
		}
	}
}

// A role that names a direction nobody stands for goes, and what is left never reads as everyone.
func TestRolesLeftOutAreNobodys(t *testing.T) {
	books := []assistantwire.RulebookConfig{{Audience: assistantwire.RulebookAudience{Roles: []string{"leader:gone"}, InjectSnapshot: true}}, {}}
	out := withRoles(books, func(string) (string, bool) { return "", false })
	if got := out[0].Audience.Roles; got == nil || len(got) != 0 {
		t.Errorf("roles left: %#v", got)
	}
	if out[1].Audience.Roles != nil {
		t.Error("a rulebook without roles got some")
	}
	if rulebookForLeader(out[0].Audience, "lead", "project") || slices.Contains(out[0].Audience.Roles, "main") {
		t.Error("the rulebook of a direction nobody stands for is read by others")
	}
	if !slices.Equal(books[0].Audience.Roles, []string{"leader:gone"}) {
		t.Error("the stored rulebooks were changed in place")
	}
}
