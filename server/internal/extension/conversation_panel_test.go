package extension

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func withConversationPanel(t *testing.T, item map[string]any, hub ...any) []byte {
	t.Helper()
	return with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{"ui": []any{item}}
		m["permissions"] = map[string]any{"hub": hub}
	})
}

// A side panel opened from a conversation: only a side panel may be one, it may have an icon, it is offered only for
// the kinds of conversation the extension may read, and being told which one is open is agreed to like a permission.
func TestConversationPanelDeclaration(t *testing.T) {
	panel := map[string]any{"id": "p", "title": "Notes", "placement": "side_panel", "icon": "doc", "conversation": true}
	told := mustParse(t)(withConversationPanel(t, panel, "assistant.read", "agents.read"))
	for name, c := range map[string]struct {
		granted []string
		want    []wire.UIConversationKind
	}{
		"both":      {[]string{"assistant.read", "agents.read"}, []wire.UIConversationKind{"assistant", "agent"}},
		"assistant": {[]string{"assistant.read"}, []wire.UIConversationKind{"assistant"}},
		"agents":    {[]string{"agents.read"}, []wire.UIConversationKind{"agent"}},
		"neither":   {[]string{"todos.read"}, nil},
	} {
		if got := told.UIs()[0].ConversationKinds(c.granted); !slices.Equal(got, c.want) {
			t.Errorf("%s: offered for %v, want %v", name, got, c.want)
		}
	}
	if _, err := Parse(withConversationPanel(t, map[string]any{"id": "p", "title": "Notes", "placement": "nav_page", "conversation": true}, "agents.read")); err == nil {
		t.Error("a nav_page opened from a conversation was accepted")
	}
	plain := mustParse(t)(withConversationPanel(t, map[string]any{"id": "p", "title": "Notes", "placement": "side_panel"}, "assistant.read", "agents.read"))
	if kinds := plain.UIs()[0].ConversationKinds([]string{"assistant.read", "agents.read"}); kinds != nil {
		t.Errorf("a panel that did not ask is offered for %v", kinds)
	}
	if Digest(plain) == Digest(told) {
		t.Error("being told which conversation is open is agreed to")
	}
	const line = "知道你正在看哪个会话"
	if got := fmt.Sprint(Explain(told)); !strings.Contains(got, line) {
		t.Errorf("explained: %s", got)
	}
	if got := fmt.Sprint(Added(plain, told)); !strings.Contains(got, line) {
		t.Errorf("an upgrade that starts asking says so: %s", got)
	}
	if got := fmt.Sprint(Added(told, told)); strings.Contains(got, line) {
		t.Errorf("asked again: %s", got)
	}
}
