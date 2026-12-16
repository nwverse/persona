package node

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

func (n *Node) execution() *sessionexec.Directory { return n.assistantSessions().Execution() }

func (n *Node) assistantSessions() *assistant.Sessions { return &n.switches().sessions }

// Wait outside the input reservation. A start supplies its own first prompt.
func (n *Node) inputTurn(ctx context.Context, id string) (func(), error) {
	return n.execution().Begin(ctx, id, admissionFrom(ctx), func() error {
		if err := n.starts.wait(ctx, id); err != nil {
			return err
		}
		return n.switches().wait(ctx, id)
	})
}

func (n *Node) ourInput(pane, box string) bool {
	text, ok := n.execution().Input().Recent(pane)
	b := strings.Join(strings.Fields(box), "")
	return ok && b != "" && (strings.HasPrefix(strings.Join(strings.Fields(text), ""), b) || pastePlaceholder.MatchString(box))
}
