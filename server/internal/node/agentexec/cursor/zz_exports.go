package cursor

// Transitional exports retained for active callers outside agentexec/cursor.
// Dead and internal-only E* exports have been retired (Refs #41307, #33387).

type ECursorACPState = cursorACPState
type ECursorACPMeta = cursorACPMeta
type EAcpRPCMessage = acpRPCMessage

var ECursorUUID = cursorUUID
var ECursorACPBridgeRestart = cursorACPBridgeRestart
var ECursorACPPermissionModes = cursorACPPermissionModes
var EErrCursorACPUnavailable = errCursorACPUnavailable
var EErrCursorACPAuthRequired = errCursorACPAuthRequired

const ECursorIDPrefix = cursorIDPrefix
const ECursorLaunchSlack = cursorLaunchSlack
const ECursorACPSessionsDir = cursorACPSessionsDir
const ECursorACPStateName = cursorACPStateName
const ECursorACPRuntimeID = cursorACPRuntimeID
const ECodeCursorACPUnavailable = codeCursorACPUnavailable
const ECodeCursorACPHandshakeFailed = codeCursorACPHandshakeFailed
const ECodeCursorACPAuthRequired = codeCursorACPAuthRequired
const ECursorApprovalPrefix = cursorApprovalPrefix
const ECursorHooksOffFile = cursorHooksOffFile

var EIsCursorSessionID = isCursorSessionID
var ECursorNativeID = cursorNativeID
var ECursorWorkspaceDir = cursorWorkspaceDir
var ENewCursorACPBridge = newCursorACPBridge
var ENormalizeCursorACPMode = normalizeCursorACPMode
var EReadCursorACPState = readCursorACPState
var EWriteCursorACPState = writeCursorACPState
var ECursorACPSessionsRoot = cursorACPSessionsRoot
var EReadCursorACPDiskSession = readCursorACPDiskSession
var ECursorACPUUIDFromID = cursorACPUUIDFromID
var ESetCursorACPExternalOpen = setCursorACPExternalOpen
var ECursorACPAlwaysKeys = cursorACPAlwaysKeys
var EAcquireCursorACPSessionLock = acquireCursorACPSessionLock
var ECursorACPAutoApprove = cursorACPAutoApprove
var EFindCursorAgentExecutable = findCursorAgentExecutable
var EStartCursorACPProc = startCursorACPProc
var ECursorApprovalID = cursorApprovalID
var ECursorHookCommand = cursorHookCommand
var EIsCursorPersonaEntry = isCursorPersonaEntry
var ECursorHookBin = cursorHookBin
var ECursorHooksWanted = cursorHooksWanted
var EEditCursorHooks = editCursorHooks
var ECursorHooksState = cursorHooksState
