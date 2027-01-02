package persona.feature.chat

import persona.core.contracts.Injected
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.domain.answer.ApprovalActionSummary

// The constant-false branches in the readers disappear before shrinking.
internal fun observeForwardWrite(block: ChatLinkContext, xml: String) = Unit
internal fun observeForwardRead(text: String, parsed: Pair<List<ChatLinkContext>, String>) = Unit
internal fun observeChatSearch(item: Item, fields: List<Pair<String, String>>) = Unit
internal fun observeInjected(item: Item, local: Injected?) = Unit
internal fun observeExecutionName(candidate: String?, label: String?, local: String?) = Unit
internal fun observeReplyLanguage(item: Item, locale: String, offered: Boolean) = Unit
internal fun observeToolPresentation(item: Item) = Unit
internal fun observeChatWebLink(value: String, web: String?) = Unit
internal fun observePermissionTitle(card: Interaction, action: ApprovalActionSummary) = Unit
