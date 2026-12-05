package toolfold

// Scene is the conversation role a folding decision is made for. The manager derives it from session facts it
// already holds (role, guest, supervise/aside tool set, caller space, Agent leader tools); the scene never crosses
// the wire as a protocol value.
//
// Scene is a closed set of comparable values rather than a string alias: the domain-layer ratchets count named
// primitive types in a new library with zero allowance, and the closed set also makes an unknown scene explicit
// (the zero Scene is "no scene", handled as the safe legacy path).
type Scene struct{ name string }

// Name returns the stable scene name used in logs, tests and the settings/docs vocabulary.
func (s Scene) Name() string { return s.name }

// String implements fmt.Stringer with the stable scene name.
func (s Scene) String() string { return s.name }

// Valid reports whether s is one of the declared scenes.
func (s Scene) Valid() bool {
	switch s {
	case SceneMain, SceneLeader, SceneBackground, SceneOrdinary, SceneSpace, SceneAside,
		SceneAgent, SceneAgentLeader, SceneGuest:
		return true
	default:
		return false
	}
}

// ParseScene returns the declared scene for a stable name. It returns the zero Scene and false for an unknown name.
func ParseScene(name string) (Scene, bool) {
	for _, s := range AllScenes() {
		if s.name == name {
			return s, true
		}
	}
	return Scene{}, false
}

// AllScenes returns every declared scene in a stable order.
func AllScenes() []Scene {
	return []Scene{
		SceneMain, SceneLeader, SceneBackground, SceneOrdinary, SceneSpace,
		SceneAside, SceneAgent, SceneAgentLeader, SceneGuest,
	}
}

// The declared scenes, matching the design's role table (section 4.3).
var (
	// SceneMain is the owner's main assistant conversation (toolVisibilityRole == main).
	SceneMain = Scene{name: "main"}
	// SceneLeader is a direction leader conversation (toolVisibilityRole == leader).
	SceneLeader = Scene{name: "leader"}
	// SceneBackground is a background supervisor round (tool_set == supervise); its list is already narrow (roundTools).
	SceneBackground = Scene{name: "background"}
	// SceneOrdinary is an ordinary assistant side conversation outside a Space.
	SceneOrdinary = Scene{name: "ordinary"}
	// SceneSpace is an ordinary assistant conversation whose caller works inside a Space.
	SceneSpace = Scene{name: "space"}
	// SceneAside is a side chat listing its read-only aside tools.
	SceneAside = Scene{name: "aside"}
	// SceneAgent is a Persona-started coding Agent or other non-assistant session without leader tools.
	SceneAgent = Scene{name: "agent"}
	// SceneAgentLeader is an Agent session that also holds a task leader's plan/review tools.
	SceneAgentLeader = Scene{name: "agent_leader"}
	// SceneGuest is a guest, meeting-room or group-visitor session; it is never folded.
	SceneGuest = Scene{name: "guest"}
)

// Scene byte budgets for the fixed core sets (design section 4.3). The budget test measures the real compact
// definitions with prompts.Tool and fails if a core grows past its cap. Caps are in bytes (KiB).
const (
	MainCoreBudget        = 40 * 1024
	LeaderCoreBudget      = 60 * 1024
	OrdinaryCoreBudget    = 18 * 1024
	SpaceCoreBudget       = 18 * 1024
	AgentCoreBudget       = 12 * 1024
	AgentLeaderCoreBudget = 22 * 1024
)

// SceneBudget returns the pinned core byte budget for a folding scene, or 0 for scenes that do not use a new core
// (Background, Aside, Guest).
func SceneBudget(scene Scene) int {
	switch scene {
	case SceneMain:
		return MainCoreBudget
	case SceneLeader:
		return LeaderCoreBudget
	case SceneOrdinary:
		return OrdinaryCoreBudget
	case SceneSpace:
		return SpaceCoreBudget
	case SceneAgent:
		return AgentCoreBudget
	case SceneAgentLeader:
		return AgentLeaderCoreBudget
	default:
		return 0
	}
}

// foldingScene reports whether the ST1 folding policy owns the scene's core set. Background and Aside keep their
// existing narrow-list semantics and Guest is never folded (design section 4.9).
func foldingScene(scene Scene) bool {
	return SceneBudget(scene) > 0
}
