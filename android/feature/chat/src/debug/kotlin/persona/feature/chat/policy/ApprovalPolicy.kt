package persona.feature.chat.policy

import persona.core.data.ProjectionAdapters
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.AvailableAction

/** Preserve the panel's short-circuit and return the domain's actual list, before it tests for Dismiss. */
internal object ApprovalPolicy {
    fun actions(entry: AnswerEntry, kind: String, locked: Boolean): List<AvailableAction> {
        val actions = persona.core.domain.answer.ApprovalPolicy.actions(entry, kind, locked)
        if (ProjectionAdapters.enabled) ProjectionAdapters.approvalPolicy(entry, kind, locked, actions)
        return actions
    }
}
