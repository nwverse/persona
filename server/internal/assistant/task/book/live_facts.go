package book

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var agentLabel = textfmt.AgentLabel

const clubAgentRunSource = "club_agent"

func probeDir(cwd string) bool { return northstar.ProbeDir(cwd) }

// ListedTodo is a row plus the index fact the light count needs; route presentation stays in the root package.
type ListedTodo struct {
	todo        Todo
	hasChildren bool
}

// LiveTodos is one consistent light-count projection: listed rows, their ids, how many closed ones are left out, and
// the cold count the caller asks for after releasing the lock.
type LiveTodos struct {
	rows        []ListedTodo
	iDs         map[string]bool
	coldDone    int
	countAbsent func(context.Context) (int, error)
}

// Todo returns the row behind this listing.
func (v ListedTodo) Todo() Todo { return v.todo }

// HasChildren reports whether the row has child tasks.
func (v ListedTodo) HasChildren() bool { return v.hasChildren }

// ColdDone returns the number of closed rows omitted from the live list.
func (v LiveTodos) ColdDone() int { return v.coldDone }

// IDs returns the listed row IDs.
func (v LiveTodos) IDs() map[string]bool { return v.iDs }

// Rows returns the listed rows.
func (v LiveTodos) Rows() []ListedTodo { return v.rows }
