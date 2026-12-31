package larkgate

// W10-1d2 test-only lowercase aliases for relocated node white-box suites.
const (
	larkPreviewMaxBodyRunes    = LarkPreviewMaxBodyRunes
	larkPreviewMinBodyRunes    = LarkPreviewMinBodyRunes
	larkPreviewMaxBodyCapRunes = LarkPreviewMaxBodyCapRunes
	larkPreviewMaxMentions     = LarkPreviewMaxMentions
	larkPreviewMaxMentionRunes = LarkPreviewMaxMentionRunes
)

var (
	larkPreviewVerdictEligible  = LarkPreviewVerdictEligible
	larkPreviewEnabled          = LarkPreviewEnabled
	larkPreviewMaxRunes         = LarkPreviewMaxRunes
	larkMessagePreviewForCalls  = LarkMessagePreviewForCalls
	larkPreviewCallStatic       = LarkPreviewCallStatic
	larkMessagePreview          = LarkMessagePreview
	larkMessagePreviewWithLimit = LarkMessagePreviewWithLimit
	larkPreviewBody             = LarkPreviewBody
	larkPreviewMentions         = LarkPreviewMentions
	larkPreviewContentText      = LarkPreviewContentText
	larkCLIMessageParts         = LarkCLIMessageParts
)

// W10-1d2 test-only lowercase aliases for relocated edit/usage/rule suites.
var (
	editableTextFields               = EditableTextFields
	buildEditedLarkBody              = BuildEditedLarkBody
	verifyEditedLarkBody             = VerifyEditedLarkBody
	editableSplice                   = EditableSplice
	wrapEditedCommandWithErrorNotice = WrapEditedCommandWithErrorNotice
	shellSingleQuote                 = ShellSingleQuote
	gateUsageRequested               = GateUsageRequested
	gateUsage                        = GateUsageText
	gateCommandWrapper               = GateCommandWrapper
	gateUsagePipeline                = GateUsagePipeline
	safeCommandName                  = SafeCommandName
	gateWrite                        = GateWrite
	gateWriteDepth                   = GateWriteDepth
	gateWriteRe                      = GateWriteRe
	callTitle                        = CallTitle
	wholeCommandReads                = WholeCommandReads
	wholeCommandTitle                = WholeCommandTitle
	larkKnownWrite                   = LarkKnownWrite
	canRelaxNonGatedBypassScript     = CanRelaxNonGatedBypassScript
	larkCallHasVoiceHardBlocks       = LarkCallHasVoiceHardBlocks
)

const (
	editedCommandWrapPrefix = EditedCommandWrapPrefix
	editedCommandWrapMiddle = EditedCommandWrapMiddle
	editedCommandWrapSuffix = EditedCommandWrapSuffix
	gateWrapperMark         = GateWrapperMark
	legacyWrapperMark       = LegacyWrapperMark
)
