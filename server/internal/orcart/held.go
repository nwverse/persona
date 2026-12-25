package orcart

import (
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
)

// A message somebody sends is in the journal the moment Orca takes it, but not in its place yet. Orca writes the row at
// the event of the send and moves it to the event with which the agent gets it: at once while the agent runs, seconds
// later when it has to start. When the agent never gets it (stopped first, failed to start, Orca restarted) the event
// that says so moves the row as well, so every message comes to a place it keeps. A row is known by its place, and one
// that still moves would be a second message after it: a page leaves it out until then. Checked on Orca 1.4.322; the
// code is the same since 1.4.272.

// sentMessage is what a page says of one message among its rows (submissions).
type sentMessage struct {
	ClientMessageID string `json:"clientMessageId"`
	DispatchState   string `json:"dispatchState"`
	// HandedOverAt is when the agent got it. An Orca that keeps no note of that (HandoverRecorded) moves no row.
	HandoverRecorded bool    `json:"handoverRecorded"`
	HandedOverAt     float64 `json:"handedOverAt"`
}

// placed are the rows of a page without those of the messages Orca still holds. A message the page says nothing about
// is in its place.
func placed(rows []JournalItem, submissions json.RawMessage) []JournalItem {
	var sent []sentMessage
	_ = json.Unmarshal(submissions, &sent) // what has another shape in a newer Orca says nothing
	held := map[string]bool{}
	for _, m := range sent {
		if m.DispatchState == "pending" && m.HandoverRecorded && m.HandedOverAt == 0 {
			held[m.ClientMessageID] = true
		}
	}
	if len(held) == 0 {
		return rows
	}
	return slices.DeleteFunc(rows, func(row JournalItem) bool {
		escaped, ok := strings.CutPrefix(row.ItemID, "orca:")
		id, err := url.PathUnescape(escaped)
		return ok && err == nil && held[id]
	})
}

// unreadableRetry is the pause before a read of a journal Orca could not read is made once more.
const unreadableRetry = 100 * time.Millisecond

// unreadable: Orca could not read the chat's journal just now, which happens for a moment while the chat goes on.
func unreadable(err error) bool {
	const code = "agent_session_journal_unreadable"
	var e *Error
	return errors.As(err, &e) && (e.Code == code || e.Message == code)
}
