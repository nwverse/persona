package persona.feature.chat

import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.domain.answer.ApprovalActionSummary

// The constant-false branches in the readers disappear before shrinking.
internal fun observeToolPresentation(item: Item) = Unit
internal fun observeChatWebLink(value: String, web: String?) = Unit
internal fun observePermissionTitle(card: Interaction, action: ApprovalActionSummary) = Unit
