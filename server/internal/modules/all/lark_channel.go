package all

import (
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The Feishu channel's successor reservation is a product fact, not the Lark module's provider: it must survive the
// persona_core_only and persona_without_lark builds so an installed successor cannot take the reserved channel while
// the built-in bot is absent. It therefore lives in this untagged file, beside the other always-present composition
// facts (builtin_program_modules.go), and names only core-held ids.
func init() {
	botport.ReserveChannel(capabilitywire.SuccessorDecl{
		Capability:     larksyncwire.CapabilityBot,
		Point:          "channel",
		ExtensionID:    larkhost.ModuleID,
		ContributionID: channel.Feishu,
	})
}
