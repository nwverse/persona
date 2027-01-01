//go:build !persona_without_knowledge_history && !persona_without_knowledge_ui && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/knowledgeuihost/historyadapt"
)

func init() {
	knowledgeuihost.Provide(knowledgeuihost.ModuleID, historyadapt.New)
}
