//go:build !persona_without_knowledge_history && !persona_without_knowledge_ui && !persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func init() { wantStandards = append(wantStandards, "knowledge-history") }

func TestKnowledgeHistoryHostBindingWithoutBundledProducer(test *testing.T) {
	if !knowledgeuihost.InBuild(moduleswitch.Set{}) {
		test.Fatal("knowledgeuihost provider missing")
	}
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if program.Module == "knowledge-history" {
			test.Fatal("knowledge-history bundled standard producer should be retired")
		}
	}
	for _, module := range Builtin() {
		if module.Info().ID == "knowledge-history" {
			test.Fatal("history still registered in the module kernel")
		}
	}
}
