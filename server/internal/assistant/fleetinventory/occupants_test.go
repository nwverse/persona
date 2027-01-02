package fleetinventory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// occupantBook is a manager whose sessions are linked to to-dos, some of which the owner's conversations are not told of.
type occupantBook struct {
	main, at         string // the main conversation and its computer
	links            map[string][]string
	told             map[string]bool
	runsErr, toldErr error
	titles           map[string]string
	bounded          bool // every read had a deadline
}

func (b *occupantBook) OccupantMain(machine string) (string, bool) {
	return b.main, b.at == "" || b.at == machine
}

func (b *occupantBook) OccupantRuns(ctx context.Context, sessions map[string]bool) (spacework.Runs, error) {
	_, b.bounded = ctx.Deadline()
	var runs spacework.Runs
	for session, todos := range b.links {
		for _, todo := range todos {
			if sessions[session] {
				runs.Add(session, todo, "an older name of mac", "/work/repo")
			}
		}
	}
	return runs, b.runsErr
}

func (b *occupantBook) OccupantTodosTold(ctx context.Context, _ []string) (map[string]bool, error) {
	_, bounded := ctx.Deadline()
	b.bounded = b.bounded && bounded
	return b.told, b.toldErr
}

func (b *occupantBook) OccupantTitle(_, session string) string { return b.titles[session] }

// refusal is what the owner reads when a start on "mac" is refused while sessions work there.
func (b *occupantBook) refusal(t *testing.T, sessions ...proto.Session) string {
	t.Helper()
	for i := range sessions {
		sessions[i].Status = proto.StatusWorking
	}
	var l SessionList
	l.KeepObserved(Observe("mac", sessions, time.Time{}, nil, Previous{}, false))
	args := i18n.Args{"count": len(sessions), "limit": len(sessions), admissionline.ProcsArgSource: admissionline.ProcsSourceSessions}
	var line Occupants
	line.Add("mac", l.Previous("mac"), args, 0)
	line.Name(t.Context(), b)
	return admissionline.FormatReasonText("en", admissionline.Message(admissionline.ProcsKey, args), false)
}

func agentRow(id, title string) proto.Session {
	return proto.Session{SessionID: id, Title: title, Cwd: "/work/repo"}
}

func chatRow(id, title string) proto.Session {
	return proto.Session{SessionID: id, Title: title, Assistant: true, Cwd: "/home/dev/.persona/assistant"}
}

// A session ever linked to a to-do the owner's conversations are not told of is counted, whatever its own title repeats;
// what cannot be told now is taken for such a to-do.
func TestOccupantsOfHiddenTodosAreOnlyCounted(t *testing.T) {
	const secret = "Clinic paperwork"
	rows := []proto.Session{agentRow("held", secret), agentRow("plain", "Quarterly numbers")}
	links := map[string][]string{"held": {"todo_open", "todo_hidden"}, "plain": {"todo_plain"}}
	shown := map[string]bool{"todo_open": true, "todo_plain": true}
	for _, c := range []struct {
		name string
		book occupantBook
		want string
	}{
		{"told not to", occupantBook{links: links, told: map[string]bool{"todo_open": true, "todo_plain": true, "todo_hidden": false}}, "Active: Quarterly numbers, 1 private space session."},
		{"left undecided", occupantBook{links: links, told: shown}, "Active: Quarterly numbers, 1 private space session."},
		{"history not read", occupantBook{links: links, told: shown, toldErr: errors.New("no store")}, "Active: 2 private space sessions."},
		{"to-dos not loaded", occupantBook{runsErr: errors.New("no store")}, "Active: 2 private space sessions."},
		{"no to-do", occupantBook{}, "Active: " + secret + ", Quarterly numbers."},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := c.book.refusal(t, rows...)
			if !strings.Contains(got, c.want) {
				t.Errorf("refusal = %q, want %q in it", got, c.want)
			}
			if !c.book.bounded {
				t.Error("the reads have no deadline")
			}
		})
	}
}

func TestOccupantsNameMainConversation(t *testing.T) {
	alpha, beta := chatRow("chat-1", "Direction Alpha"), chatRow("chat-2", "Direction Beta")
	for _, c := range []struct {
		name string
		book occupantBook
		rows []proto.Session
		want string
	}{
		{"configured", occupantBook{main: "chat-2", at: "mac"}, []proto.Session{alpha, beta}, "Active: main chat, Direction Alpha"},
		{"configured elsewhere", occupantBook{main: "chat-2", at: "other"}, []proto.Session{alpha, beta}, "Active: Direction Alpha, Direction Beta"},
		{"the only one", occupantBook{}, []proto.Session{alpha, agentRow("w", "Build")}, "Active: main chat, Build"},
		{"none configured of several", occupantBook{}, []proto.Session{alpha, beta}, "Active: Direction Alpha, Direction Beta"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.book.refusal(t, c.rows...); !strings.Contains(got, c.want) {
				t.Errorf("refusal = %q, want %q in it", got, c.want)
			}
		})
	}
}

func TestOccupantsPreferWhatTheSessionWorksOn(t *testing.T) {
	book := occupantBook{titles: map[string]string{"a": " Renew the passport "}}
	if got := book.refusal(t, agentRow("a", "agent one"), agentRow("b", "agent two")); !strings.Contains(got, "Active: Renew the passport, agent two") {
		t.Errorf("refusal = %q", got)
	}
}

func TestOccupantsWithoutSnapshotAreNotNamed(t *testing.T) {
	args := i18n.Args{"count": 4, "limit": 4}
	var line Occupants
	line.Add("mac", Previous{}, args, 0)
	line.Name(t.Context(), nil)
	(*Occupants)(nil).Add("mac", Previous{}, args, 0)
	if len(args) != 2 {
		t.Errorf("args = %v, want them as they were", args)
	}
}
