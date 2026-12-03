package persona.spacepro.hooks

/**
 * Pure routing for the Android App Functions Persona Space Pro registers (#21529).
 *
 * The system calls a function by its identifier, `<entry-point class FQN>#<method>` (for example
 * `persona.spacepro.hooks.BasePersonaAppFunctionService#enterDemo`); [methodNames] ties each
 * [PicoOsHooks.declaredFunctions] id to that method, and [resolve] turns a call into the same
 * [PicoOsHooks.ResolvedIntentCommand] the intent actions produce. No `android.*` here so it stays unit-testable.
 */
object AppFunctionDispatcher {
    /** Fully qualified name of the KSP entry point; part of every public function identifier. */
    const val ENTRY_POINT_CLASS = "persona.spacepro.hooks.BasePersonaAppFunctionService"

    /**
     * Detail sent back when Android refused to start the cockpit outright (no such activity, or a security refusal). A
     * blocked background start is not reported, so it gets [DETAIL_SHOWN] instead.
     */
    const val DETAIL_NOT_SHOWN = "open Persona first"

    /**
     * Detail sent back when the cockpit accepted the request. Android does not report a blocked background
     * activity start to the caller, so this says "requested", never that a window is on screen.
     */
    const val DETAIL_SHOWN = "requested"

    /** PicoOsHooks function id -> method name the App Functions compiler publishes. Renaming a method is a public change. */
    val methodNames: Map<String, String> = linkedMapOf(
        "persona.open_assistant" to "openAssistant",
        "persona.open_agents" to "openAgents",
        "persona.review_needs_you" to "reviewNeedsYou",
        "persona.open_agent_window" to "openAgentWindow",
        "persona.open_remote_screen" to "openRemoteScreen",
        "persona.start_qr_pairing" to "startQrPairing",
        "persona.enter_demo" to "enterDemo",
    )

    sealed interface Outcome {
        val functionId: String

        data class Dispatch(
            override val functionId: String,
            val command: PicoOsHooks.ResolvedIntentCommand,
        ) : Outcome

        data class Rejected(override val functionId: String, val reason: Reason) : Outcome
    }

    enum class Reason { UnknownFunction, PartialAgentTarget }

    /** What the caller gets back: [accepted] only when the request reached the cockpit. */
    data class Result(val functionId: String, val accepted: Boolean, val detail: String)

    /** The device-wide identifier of [functionId], or null when it is not a declared function. */
    fun identifier(functionId: String): String? = methodNames[functionId]?.let { "$ENTRY_POINT_CLASS#$it" }

    /**
     * Maps one call to a command. The App Functions runtime ignores Kotlin defaults, so omitted optionals arrive
     * null or empty: blank strings count as absent. An agent window needs both ids or neither; an external caller
     * never gets the controller's "first session" fallback for a half-specified target.
     */
    fun resolve(functionId: String, machineId: String? = null, sessionId: String? = null): Outcome {
        val machine = machineId?.takeIf { it.isNotBlank() }
        val session = sessionId?.takeIf { it.isNotBlank() }
        val command = when (functionId) {
            "persona.open_assistant" -> PicoOsHooks.ResolvedIntentCommand.OpenAssistant
            "persona.open_agents" -> PicoOsHooks.ResolvedIntentCommand.OpenAgents
            "persona.review_needs_you" -> PicoOsHooks.ResolvedIntentCommand.ReviewNeedsYou
            "persona.open_agent_window" -> {
                if ((machine == null) != (session == null)) {
                    return Outcome.Rejected(functionId, Reason.PartialAgentTarget)
                }
                PicoOsHooks.ResolvedIntentCommand.OpenAgentWindow(machine, session)
            }
            "persona.open_remote_screen" -> PicoOsHooks.ResolvedIntentCommand.OpenRemoteScreen(machine)
            "persona.start_qr_pairing" -> PicoOsHooks.ResolvedIntentCommand.StartQrPairing
            "persona.enter_demo" -> PicoOsHooks.ResolvedIntentCommand.EnterDemo
            else -> return Outcome.Rejected(functionId, Reason.UnknownFunction)
        }
        return Outcome.Dispatch(functionId, command)
    }

    /** A rejected call is never reported as accepted, whatever [shown] says. */
    fun result(outcome: Outcome, shown: Boolean): Result = when (outcome) {
        is Outcome.Dispatch -> Result(outcome.functionId, shown, if (shown) DETAIL_SHOWN else DETAIL_NOT_SHOWN)
        is Outcome.Rejected -> Result(
            outcome.functionId,
            accepted = false,
            detail = when (outcome.reason) {
                Reason.UnknownFunction -> "unknown function"
                Reason.PartialAgentTarget -> "machineId and sessionId go together"
            },
        )
    }
}
