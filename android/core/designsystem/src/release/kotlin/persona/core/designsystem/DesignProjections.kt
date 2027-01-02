package persona.core.designsystem

import persona.core.contracts.Session
import persona.core.domain.StarPromptEvent
import persona.core.domain.StarPromptState
import persona.core.domain.StarPromptStep

internal const val observeDesignDecisions = false
internal fun observeStarPrompt(before: StarPromptState, event: StarPromptEvent, now: Long, step: StarPromptStep) = Unit
internal fun observeSessionName(session: Session, mark: AgentMarkSpec) = Unit
