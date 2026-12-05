package toolfold

// Settings values for assistant.tool_folding_sensitive (design section 6.1). They are plain string constants so the
// settings wire stays a closed enum validated by the assistant setter.
const (
	// SensitiveModeExclude (default): S2 tools are excluded by default in unrelated scenes (wired in ST4).
	SensitiveModeExclude = "exclude"
	// SensitiveModeFold: S2 tools are only folded behind the meta-tools, not excluded.
	SensitiveModeFold = "fold"
)

// Sensitivity is the exposure class of a tool definition (design section 4.2/4.7). It is a closed set of values,
// not a numeric alias, so the domain ratchets count no named primitive in this new library.
type Sensitivity struct{ level uint8 }

// Level orders the classes: normal < outward < high.
func (s Sensitivity) Level() uint8 { return s.level }

// String returns the stable class name used by settings and logs.
func (s Sensitivity) String() string {
	switch s {
	case SensitivityOutward:
		return "outward"
	case SensitivityHigh:
		return "high"
	default:
		return "normal"
	}
}

// Valid reports whether s is one of the declared classes.
func (s Sensitivity) Valid() bool {
	return s == SensitivityNormal || s == SensitivityOutward || s == SensitivityHigh
}

const (
	sensitivityNormal  uint8 = 0
	sensitivityOutward uint8 = 1
	sensitivityHigh    uint8 = 2
)

// The declared sensitivity classes.
var (
	// SensitivityNormal is an ordinary tool with no special exposure class (the default).
	SensitivityNormal = Sensitivity{level: sensitivityNormal}
	// SensitivityOutward is an outward-sending or writing tool (mail_send, message_send…): it may stay in a core set.
	SensitivityOutward = Sensitivity{level: sensitivityOutward}
	// SensitivityHigh is an S2 tool: privileged execution, credential stores, network operations, desktop/device
	// control or endpoint probing. S2 never enters a fixed core set and is excluded by default in unrelated scenes.
	SensitivityHigh = Sensitivity{level: sensitivityHigh}
)

// HighSensitivityTools is the built-in S2 table for the first stage (design section 4.2). It is an exact-name table:
// there is deliberately no name-prefix or substring heuristic, because a heuristic would either miss a real
// high-sensitivity tool or misclassify an unrelated one. Extension and connector tools declare their class through
// the manifest field contributes.mcp_tools[].sensitivity (parsed in ST4); the declared callback supplies those.
var HighSensitivityTools = map[string]struct{}{
	"secret_run":        {}, // privileged secret/credential execution
	"computer_run":      {}, // desktop/computer control
	"browser_run":       {}, // browser/endpoint driving
	"iphone_do":         {}, // iPhone/device control
	"cloud_host_action": {}, // cloud/host operations
	"model_probe":       {}, // endpoint/model probing
	"machine_redeploy":  {}, // machine redeployment / operations
	"launcher_import":   {}, // launcher/configuration import
	"skill_import":      {}, // skill import (executable content)
}

// BuiltinSensitivity returns the exact-table class of a built-in tool name. Unknown names are Normal; the table is
// the only built-in source of High.
func BuiltinSensitivity(name string) Sensitivity {
	if _, high := HighSensitivityTools[name]; high {
		return SensitivityHigh
	}
	return SensitivityNormal
}

// SensitivityOf resolves a tool's class from the built-in exact table and an optional manifest declaration callback.
// The declaration uses the same closed values (the ST4 manifest parser maps "normal"|"outward"|"high"); the stronger
// class wins so a built-in S2 name can never be downgraded by a declaration. A nil declared callback means "no
// extension declaration", as in ST1.
func SensitivityOf(name string, declared func(string) Sensitivity) Sensitivity {
	got := BuiltinSensitivity(name)
	if declared != nil {
		if d := declared(name); d.Valid() && d.level > got.level {
			got = d
		}
	}
	return got
}

// DefaultExcluded reports whether an S2 tool is excluded by default for a scene under the
// assistant.tool_folding_sensitive=exclude policy (the default; ST4 wires this into visibility). The matrix is the
// design's section 4.7: Ordinary, Space, Agent, AgentLeader and Aside never expose S2 by default; Main and Leader
// fold S2 but keep it discoverable; Background and Guest keep their existing narrow/guest semantics and are not
// changed by this rule. Non-high classes are never excluded here. Explicit allowlists may override the exclusion at
// the hub visibility layer (ST4); an overridden S2 tool still never enters Core(scene).
func DefaultExcluded(scene Scene, s Sensitivity) bool {
	if s != SensitivityHigh {
		return false
	}
	switch scene {
	case SceneOrdinary, SceneSpace, SceneAgent, SceneAgentLeader, SceneAside:
		return true
	default:
		return false
	}
}
