package imessagetest

import (
	"testing"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Every inbox kind the standalone manifest declares has its own description for the models (prompts/inbox/kinds/imessage.md).
func TestKindsAreDescribed(t *testing.T) {
	_, raw := BuildBinary(t)
	parsed, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	connectors := parsed.Connectors()
	if len(connectors) != 1 || len(connectors[0].Kinds) == 0 {
		t.Fatal("no kinds declared")
	}
	err = connectorwire.CheckKinds(connectors[0].Kinds, func(kind string) string {
		return prompts.RenderInboxItem(prompts.InboxItem{Source: "imessage", Kind: kind})
	})
	if err != nil {
		t.Fatal(err)
	}
}
