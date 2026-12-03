//go:build !persona_without_knowledge_history && !persona_without_knowledge_ui && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	knowledgehistory "github.com/nwverse/persona/server/internal/modules/knowledge-history"
)

// The knowledge history import's module: its layer, which the assistant reaches through internal/knowledgeuihost.
// persona_without_knowledge_ui, the tag from before the module had its own id (#16266), still leaves it out.
func init() {
	modules = append(modules, knowledgehistory.Module{})
	knowledgeuihost.Provide(knowledgehistory.Module{}.Info().ID, func(h knowledgeuihost.Host) knowledgeuihost.Layer { return knowledgehistory.New(h) })
}
