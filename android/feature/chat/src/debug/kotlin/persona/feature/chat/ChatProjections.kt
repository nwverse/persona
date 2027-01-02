package persona.feature.chat

import java.lang.ref.WeakReference
import java.net.URI
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReferenceArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import persona.core.contracts.Injected
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.api.SharingSiteOrigin
import persona.core.contracts.toolDisplayName
import persona.core.data.ObservedForwardBlock
import persona.core.data.ObservedForwardOrigin
import persona.core.data.ObservedForwardRead
import persona.core.data.ObservedLink
import persona.core.data.ObservedTitle
import persona.core.data.ObservedTitle.Choice
import persona.core.data.ProjectionAdapters
import persona.core.domain.answer.ApprovalActionSummary
import persona.core.domain.answer.ApprovalCommandValue
import persona.core.domain.answer.approvalCommand
import persona.core.domain.legacyInjectionText
import persona.core.domain.toolBaseName

// The same published item can supply the running summary and the row on successive recompositions.
// Do not hash arguments on the caller or hold the transcript alive for sampling.
private class Recent<T : Any>(private val same: (T, T) -> Boolean) {
    private class Sample<T : Any>(value: T, val at: Long) : WeakReference<T>(value)
    private val slots = AtomicReferenceArray<Sample<T>>(16)
    private val next = AtomicInteger()

    fun admit(value: T): Boolean {
        val now = System.nanoTime()
        for (i in 0 until slots.length()) {
            val old = slots.get(i) ?: continue
            if (now - old.at < 1_000_000_000L && same(old.get() ?: continue, value)) return false
        }
        slots.set(next.getAndIncrement() and 15, Sample(value, now))
        return true
    }
}

private val recentTools = Recent<Item> { a, b -> a === b }
private val recentLinks = Recent<String> { a, b -> a == b }
private val recentTitles = Recent<Interaction> { a, b -> a === b }
private val recentReplies = Recent<Item> { a, b -> a === b }
private val recentNotices = Recent<Item> { a, b -> a === b }
private val recentSearch = Recent<Item> { a, b -> a === b }

// Search can revisit the same published items for every keystroke. Never pass the query or snippet.
internal fun observeChatSearch(item: Item, fields: List<Pair<String, String>>) {
    if (recentSearch.admit(item)) ProjectionAdapters.chatSearch(item, fields)
}

// A forward's route, composer identity and photo handoffs are local. Build the wire view only on the worker.
private fun ChatLinkContext.forwardBlock(origin: ForwardMessage.Origin?): ObservedForwardBlock {
    val attributes = if (part.isEmpty()) extra else extra + ("part" to part)
    return ObservedForwardBlock(kind, title, url, msg, attributes, text,
        origin?.let { ObservedForwardOrigin(it.machine, it.session, it.item) })
}

internal fun observeForwardWrite(block: ChatLinkContext, xml: String,
    submit: (String, () -> ObservedForwardBlock?) -> Unit = ProjectionAdapters::forwardWrite) {
    if (block.isForward && xml.length <= 131_072) submit(xml) { block.forwardBlock(null) }
}

internal fun observeForwardRead(text: String, parsed: Pair<List<ChatLinkContext>, String>,
    submit: (String, Int, () -> ObservedForwardRead?) -> Unit = ProjectionAdapters::forwardRead) {
    val blocks = parsed.first
    if (text.length > 131_072 || blocks.size !in 1..ForwardMessage.MOST || blocks.none { it.isForward }) return
    submit(text, blocks.size) {
        val origins = blocks.map { if (it.isForward) ForwardMessage.origin(it) else null }
        val groups = forwardGroups(blocks.indices.toList()) { origins[it] }.filter { blocks[it.first()].isForward }
        ObservedForwardRead(blocks.mapIndexed { index, block -> block.forwardBlock(origins[index]) }, groups, parsed.second)
    }
}

// Chat lines and search can read the same item. Never fetch full text or queue the item itself.
internal fun observeInjected(item: Item, local: Injected?, submit: (String, Injected?) -> Unit = ProjectionAdapters::injected) {
    if (item.withdrawn || item.fullSize != null || item.source != null) return
    val text = legacyInjectionText(item) ?: return
    if (text.length <= 65_536 && recentNotices.admit(item)) submit(text, local)
}

internal fun observeExecutionName(candidate: String?, label: String?, local: String?,
    submit: (String, String?, String) -> Unit = ProjectionAdapters::executionName) {
    // A missing product has no default here, whereas the shared session reader selects one.
    if (candidate != null && local != null) submit(candidate, label, local)
}

// Only the same finished assistant text that supplied the language decision. Never request a full reply.
internal fun observeReplyLanguage(item: Item, locale: String, offered: Boolean,
    submit: (String, Int, String?, String, Boolean) -> Unit = ProjectionAdapters::replyLanguage) {
    val text = item.text ?: return
    if (item.role != "assistant" || item.kind != "text" || item.withdrawn || text.isEmpty() || !recentReplies.admit(item)) return
    submit(text, item.fullSize ?: 0, item.textLang, locale, offered)
}

private val sensitiveTools = setOf("secret_run", "secret_handoff", "command_input")

internal fun observeToolPresentation(item: Item, submit: (String, JsonElement?) -> Unit = ProjectionAdapters::toolNames) {
    val name = item.toolName ?: return
    if (name.length > 512 || toolBaseName(name.trim()) in sensitiveTools || !recentTools.admit(item)) return
    submit(name, item.toolInput)
}

internal fun observeChatWebLink(value: String, web: String?,
    submit: (String, () -> ObservedLink) -> Unit = ProjectionAdapters::linkRouting) {
    if (value.length <= 8192 && recentLinks.admit(value)) submit(value) { linkDecision(web) }
}

// Chat's syntax and numeric-host checks precede the existing public-origin test. This is not
// a download permission: Android can load LAN pages and has no distinct metadata-host category.
internal fun linkDecision(web: String?): ObservedLink {
    if (web == null) return ObservedLink.Invalid
    val port = URI(web).port
    if (port != -1 && port !in 1..65535) return ObservedLink.Invalid
    return when (classifyWebDownloadHost(web)) {
        WebDownloadHostSafety.DisallowedNumeric -> ObservedLink.Invalid
        WebDownloadHostSafety.Loopback -> ObservedLink.Private
        WebDownloadHostSafety.Allowed -> if (SharingSiteOrigin.publicOrigin(web) != null) ObservedLink.Public else ObservedLink.Private
    }
}

internal fun observePermissionTitle(card: Interaction, action: ApprovalActionSummary,
    submit: (() -> ObservedTitle?) -> Unit = ProjectionAdapters::permissionTitle) {
    if (recentTitles.admit(card)) submit { titleDecision(card, action) }
}

// Compare the semantic choice before localization. Custom summaries, gated actions and compound
// sentences have no shared title spec. Never map an opaque command to an invented empty command.
internal fun titleDecision(card: Interaction, action: ApprovalActionSummary): ObservedTitle? {
    if (card.kind != "permission" || card.secret == true || card.isSecretRun || card.isSecretHandoff ||
        card.isCommandInputPermission || card.gatedCommand != null || card.isDisplayMirror) return null
    val tool = card.toolName ?: return null
    if (tool.length > 512 || tool.isBlank() || toolBaseName(tool.trim()) in sensitiveTools ||
        card.editableText != null || !card.senderOptions.isNullOrEmpty() || card.messagePreview != null) return null
    val command = when (val raw = approvalCommand(card)) {
        is ApprovalCommandValue.Text -> raw.value
        is ApprovalCommandValue.Argv -> return null
        null -> {
            val input = card.toolInput as? JsonObject
            if (tool in setOf("Bash", "shell", "exec_command", "PowerShell") ||
                card.toolInput != null && input == null || input?.containsKey("command") == true || input?.containsKey("cmd") == true) return null
            ""
        }
    }
    val choice = when (action.verbs.singleOrNull()) {
        "create_todo" -> Choice.Create
        "edit_todo" -> Choice.Edit
        "send" -> when (tool.trim()) {
            "mail_send" -> Choice.Mail
            "message_send", "conversation_send" -> Choice.Message
            else -> return null
        }
        "unknown" -> {
            if (!card.summary.isNullOrBlank() || !card.toolTitle.isNullOrBlank() || card.agentDisplayName != null) return null
            return ObservedTitle(tool, command, Choice.Fallback, toolDisplayName(tool) ?: return null)
        }
        else -> return null
    }
    return ObservedTitle(tool, command, choice)
}
