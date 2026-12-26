package node

import larkgate "github.com/nwverse/persona/server/internal/node/larkgate"

// Test-only compatibility aliases kept for out-of-slice root test files (testkit_shard_policy_test.go,
// lark_false_positive_test.go, larkcligate_test.go, larkgate_card_context_test.go) so production code
// carries no mutable function/map forwarding globals.
var (
	commandWrappers               = larkgate.CommandWrappers
	commandShells                 = larkgate.CommandShells
	larkCLIRe                     = larkgate.LarkCLIRe
	classifyLark                  = larkgate.ClassifyLark
	classifyLarkRelaxedWithPolicy = larkgate.ClassifyLarkRelaxedWithPolicy
	larkGateRules                 = larkgate.LarkGateRules
	larkDecision                  = larkgate.LarkDecision
	larkSummary                   = larkgate.LarkSummary
	larkSummaryWithContext        = larkgate.LarkSummaryWithContext
	larkBypassSafe                = larkgate.LarkBypassSafe
	parseLoginPATH                = larkgate.ParseLoginPATH
	larkCallsHaveUserMessageSend  = larkgate.LarkCallsHaveUserMessageSend
)
