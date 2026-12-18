// Package descriptor builds the strongly typed TRAE CLI driver descriptor.
//
// The vocabulary mirrors the built-in traex descriptor in
// server/internal/agentexec/builtin/descriptors.go (the canonical field source)
// while staying independent of server/internal.
package descriptor

import (
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

// Runtime is the runtime identifier used in runtime.hello and the session
// space kind. It matches the historical agent id "traex".
const Runtime = "traex"

// Agent is the Agent id every session row carries.
const Agent = "traex"

// ExtID is the external extension identity for this plugin.
const ExtID = "persona-ext-traex"

// Name is the process/display name.
const Name = "TRAE CLI"

// ProtocolCodexWire is the W7-3b-1 pinned descriptor protocol token. The
// runtime-sdk DriverProtocol closed enum models the launch mechanism
// (cli/app-server/acp); this plugin speaks the Codex-family app-server wire
// dialect, and the slice specification pins the literal "codex" token. Peers
// built from the closed enum collapse an unknown token to "" on decode; the
// node then defaults an empty protocol to "cli" at attach. The token is
// emitted verbatim on the wire and reconciled with the core enum in W7-3c.
const ProtocolCodexWire runtimesdk.DriverProtocol = "codex"

// Version is the plugin/descriptor version reported by default.
const Version = "0.1.0"

// Options parameterizes descriptor construction.
type Options struct {
	// Version is the plugin build version. Empty defaults to Version.
	Version string
	// CLIVersion is the probed local TRAE CLI version, when known. It is
	// carried in the package block so the node/UI can show it.
	CLIVersion string
	// Available reports whether the local CLI was found. A probe failure does
	// not remove the descriptor; it flips the health/detail signal only.
	Available bool
}

// Build returns the current TRAE CLI driver descriptor aligned field-by-field
// with the built-in TraeX descriptor, plus external-package identity.
func Build(opts Options) runtimesdk.DriverDescriptor {
	version := opts.Version
	if version == "" {
		version = Version
	}
	pkgVersion := version
	if opts.CLIVersion != "" {
		pkgVersion = opts.CLIVersion
	}

	d := runtimesdk.DriverDescriptor{
		Version:   runtimesdk.DescriptorVersion,
		Family:    runtimesdk.DriverFamilyTraex,
		Protocol:  ProtocolCodexWire,
		ExtID:     runtimesdk.DriverExtID(ExtID),
		RuntimeID: runtimesdk.DriverRuntimeID(Runtime),

		DisplayName: Name,
		Aliases:     []string{"traecli", "trae-cli", "trae_cli"},
		Icon:        &runtimesdk.DriverIcon{Kind: runtimesdk.DriverIconKindBuiltin, Key: "traex"},
		SearchTerms: []string{"trae", "traex", "trae cli", "codex"},

		// The terminal start takes no permission mode; the app-server/chat
		// surface accepts the full canonical Persona mode set.
		PermissionModes:             nil,
		RefusesStartPermissionModes: true,
		ChatPermissionModes: []runtimesdk.DriverPermissionMode{
			runtimesdk.DriverPermissionModeDefault,
			runtimesdk.DriverPermissionModeAcceptEdits,
			runtimesdk.DriverPermissionModePlan,
			runtimesdk.DriverPermissionModeAuto,
			runtimesdk.DriverPermissionModeBypass,
		},
		InboxPermissionModes: []runtimesdk.DriverPermissionMode{
			runtimesdk.DriverPermissionModeDefault,
			runtimesdk.DriverPermissionModeAcceptEdits,
			runtimesdk.DriverPermissionModeAuto,
			runtimesdk.DriverPermissionModeBypass,
		},
		EffortLevels: []runtimesdk.DriverEffortLevel{
			runtimesdk.DriverEffortMinimal,
			runtimesdk.DriverEffortLow,
			runtimesdk.DriverEffortMedium,
			runtimesdk.DriverEffortHigh,
			runtimesdk.DriverEffortXHigh,
			runtimesdk.DriverEffortMax,
			runtimesdk.DriverEffortUltra,
		},
		AllowAutoEffort: false,

		Uses: &runtimesdk.DriverUses{
			InteractiveSession: true,
			HostedAssistant:    true,
			ModelInvocation:    false,
			ModelDiscovery:     true,
			HealthProbe:        true,
			TerminalPane:       true,
			ResumeSession:      true,
		},
		Dispatch: &runtimesdk.DriverDispatch{
			NativeInbox: true,
			ChatModes:   true,
		},
		Runtime: &runtimesdk.DriverRuntime{
			WireProtocols:       []runtimesdk.WireProtocol{runtimesdk.WireProtocolOpenAIResponses},
			EffortVia:           runtimesdk.EffortViaCLIFlag,
			ResumeAcrossChannel: true,
			ModelFamilies:       []string{"trae"},
		},
		Behaviors: &runtimesdk.DriverBehaviors{
			FirstMessageDirectStart: true,
			History:                 true,
			Assistant:               true,
			ModelCatalog:            true,
			TranscriptKinds:         []runtimesdk.DriverTranscriptKind{runtimesdk.DriverTranscriptCodexRollout},
		},
		Takeover: &runtimesdk.DriverTakeover{
			Supported: true,
			Kind:      runtimesdk.DriverTakeoverCodex,
		},
		Package: &runtimesdk.DriverPackage{
			Kind:    runtimesdk.DriverPackageExtension,
			Name:    ExtID,
			Version: pkgVersion,
		},
	}
	return d
}
