package hooks

import (
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

type activeAskKey struct {
	session, toolUseID string
}

// ActiveAsks counts in-flight interaction.create RPCs per session (so fallback claudeSessions rows keep
// Capabilities.Approve = true for any active hook card) and per AskUserQuestion call (so outsideAskCards suppresses
// only a duplicate transcript card for that same question, never hiding an open question behind an unrelated tool
// permission hook).
type ActiveAsks struct {
	mu           sync.Mutex
	bySession    map[string]int
	askByCall    map[activeAskKey]int
	askWithoutID map[string]int
}

func (a *ActiveAsks) Enter(ix proto.Interaction) (firstForSession bool, leave func() bool) {
	sid := ix.SessionID
	isAsk := ix.Kind == proto.IxQuestion || ix.ToolName == "AskUserQuestion"
	a.mu.Lock()
	if a.bySession == nil {
		a.bySession = map[string]int{}
	}
	a.bySession[sid]++
	firstForSession = a.bySession[sid] == 1
	if isAsk {
		if ix.ToolUseID != "" {
			if a.askByCall == nil {
				a.askByCall = map[activeAskKey]int{}
			}
			a.askByCall[activeAskKey{session: sid, toolUseID: ix.ToolUseID}]++
		} else {
			if a.askWithoutID == nil {
				a.askWithoutID = map[string]int{}
			}
			a.askWithoutID[sid]++
		}
	}
	a.mu.Unlock()
	var once sync.Once
	return firstForSession, func() bool {
		lastForSession := false
		once.Do(func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.bySession[sid]--; a.bySession[sid] <= 0 {
				delete(a.bySession, sid)
				lastForSession = true
			}
			if isAsk {
				if ix.ToolUseID != "" {
					k := activeAskKey{session: sid, toolUseID: ix.ToolUseID}
					if a.askByCall[k]--; a.askByCall[k] <= 0 {
						delete(a.askByCall, k)
					}
				} else {
					if a.askWithoutID[sid]--; a.askWithoutID[sid] <= 0 {
						delete(a.askWithoutID, sid)
					}
				}
			}
		})
		return lastForSession
	}
}

func (a *ActiveAsks) Active(session string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bySession[session] > 0
}

// CoversAsk reports whether an active AskUserQuestion hook interaction already covers (session, toolUseID).
func (a *ActiveAsks) CoversAsk(session, toolUseID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.askWithoutID[session] > 0 {
		return true
	}
	return toolUseID != "" && a.askByCall[activeAskKey{session: session, toolUseID: toolUseID}] > 0
}
