package persona.core.designsystem

import persona.core.contracts.PaseoAgent
import persona.core.contracts.Session
import persona.core.domain.StarPromptEvent
import persona.core.domain.StarPromptState
import persona.core.domain.StarPromptStep

// The app owns both modules. Do not make the design system depend on data, even in Debug.
class DesignProjections(
    val starPrompt: (StarPromptState, StarPromptEvent, Long, StarPromptStep) -> Unit,
    val sessionName: (String, String?, String) -> Unit,
)

@Volatile var designProjections: DesignProjections? = null
internal val observeDesignDecisions: Boolean get() = designProjections != null

internal fun observeStarPrompt(before: StarPromptState, event: StarPromptEvent, now: Long, step: StarPromptStep) {
    designProjections?.starPrompt?.invoke(before, event, now, step)
}

// A descriptor, provider or model-vendor badge is not a static agent name.
internal fun observeSessionName(session: Session, mark: AgentMarkSpec) {
    if (session.agent == PaseoAgent || session.driver != null) return
    designProjections?.sessionName?.invoke(session.agent.orEmpty(), session.agentLabelHint, mark.name)
}
