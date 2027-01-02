package main

import (
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func (a *app) restoreInvalidAction(id string, t tr) (string, error) {
	st, done := a.read()
	valid := entry.Invalid(st.Entries[id])
	done()
	if !valid {
		return t.s("这条不能恢复", "This entry cannot be restored"), nil
	}
	ev := store.LiveDeltaEvent{Kind: store.LiveDeltaInvalidRestore, TargetIDs: []string{id}, MarkedBy: "user"}
	if _, _, err := a.c.St.LiveDelta().Append(ev); err != nil {
		return "", err
	}
	a.invalidateMemoryCaches("delta")
	a.scheduleLiveDeltaDrain()
	return t.s("已恢复这一条失效记忆", "Restored this invalid memory"), nil
}
