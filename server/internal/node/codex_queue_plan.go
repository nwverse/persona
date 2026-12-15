package node

import "github.com/nwverse/persona/server/internal/node/codexqueue"

func planCodexQueuedNow(want string, entries []codexqueue.Entry) (codexqueue.Entry, error) {
	idx, code, msg := codexqueue.PlanSendNow(want, len(entries), func(i int) (string, string, bool) {
		e := entries[i]
		return e.ID(), e.Text(), e.TextOnly()
	})
	if code != "" {
		return codexqueue.Entry{}, refusal(code, msg, nil)
	}
	return entries[idx], nil
}
