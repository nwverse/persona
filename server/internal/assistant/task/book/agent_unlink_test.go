package book

import (
	"context"
	"errors"
	"testing"
)

type unlinkProbe func() error

func (f unlinkProbe) UnlinkTodoAgent(context.Context, string, string, string) error { return f() }

// An unlink keeps the to-do writer from before its store write until the row says so, so no relink commits in between.
// A refused store write leaves the row and its session owner as they were.
func TestUnlinkKeepsTheWriterAcrossItsStoreWrite(t *testing.T) {
	for _, refused := range []error{nil, errors.New("refused")} {
		var b *Book
		called := false
		b = New(NewConfig(WithConfigStore(func() any {
			return unlinkProbe(func() error {
				called = true
				if b.writing.TryLock() {
					b.writing.Unlock()
					t.Error("relink can commit during unlink")
				}
				return refused
			})
		})))
		key := [2]string{"box", "worker"}
		b.rows = map[string]*Todo{"task": {ID: "task", Agents: []TodoAgent{{MachineID: key[0], SessionID: key[1]}}}}
		b.activeBySession = map[[2]string]string{key: "task"}
		_, err := b.UnlinkAgent(t.Context(), "task", key[0], key[1])
		if !called || !errors.Is(err, refused) {
			t.Fatalf("called=%v err=%v, want the store's answer %v", called, err, refused)
		}
		row, _ := b.Resident("task")
		if released := refused == nil; row.Agents[0].Active() == released || (b.activeBySession[key] == "task") == released {
			t.Fatalf("refused=%v: row %+v, session owner %q", refused, row.Agents[0], b.activeBySession[key])
		}
		if !b.writing.TryLock() {
			t.Fatal("the writer was not released")
		}
		b.writing.Unlock()
	}
}
