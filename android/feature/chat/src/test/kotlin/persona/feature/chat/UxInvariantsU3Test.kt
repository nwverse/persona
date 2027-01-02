package persona.feature.chat

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.ModelRefusal
import persona.core.contracts.ProtocolCompatibility
import persona.core.domain.injectedOf
import persona.core.domain.isOwnMessage
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.chatLines
import persona.core.domain.sourceOf
import persona.core.domain.tasks.AssistantConversation
import persona.core.domain.tasks.BackgroundFolding
import persona.core.domain.tasks.SupervisionActivity
import persona.core.domain.tasks.parseSupervisionPrompt

/**
 * Wave 1 B4c (#40625) Android U3 coverage: "Owner-visible text, refusals and supervision markers."
 *
 * Drives the real Android transcript/supervision projections:
 * - owner reply round stays visible when a supervision round is absorbed into it;
 * - a model refusal stays a system line and is never treated as an owner bubble;
 * - cross-locale Interrupted notices (en, zh-Hans, ja) map a supervision round to Stopped (`failed == true`), never
 *   Handled;
 * - the older/malformed supervision fallback strips self-closing and paired internal supervision markers before fallback
 *   display while keeping the owner-visible surrounding words.
 */
class UxInvariantsU3Test {
    private fun lineItem(
        id: String,
        seq: Int,
        role: String = "assistant",
        kind: String = "text",
        text: String? = null,
        injected: Injected? = null,
        clientMsgId: String? = null,
        modelRefusal: ModelRefusal? = null,
        toolUseId: String? = null,
        toolName: String? = null,
        toolInput: kotlinx.serialization.json.JsonElement? = null,
    ) = LineItem(
        Item(
            id = id,
            seq = seq,
            role = role,
            kind = kind,
            text = text,
            injected = injected,
            clientMsgId = clientMsgId,
            modelRefusal = modelRefusal,
            toolUseId = toolUseId,
            toolName = toolName,
            toolInput = toolInput,
        ),
    )

    private fun supervisionRound(noticeText: String?): List<Item> = listOf(
        Item(
            id = "u1#0", seq = 1, role = "user", kind = "text", text = "Supervision check",
            injected = Injected(kind = "system", state = "supervise", line = "Supervision", level = "triage"),
        ),
        Item("a1#0", seq = 2, role = "assistant", kind = "text", text = "Partial reply before the interruption"),
        Item(
            id = "t1#0", seq = 3, role = "assistant", kind = "tool_use", toolUseId = "call-finish",
            toolName = "mcp__persona__supervision_finish",
            toolInput = buildJsonObject { put("visibility", "silent") },
        ),
        Item("r1#0", seq = 4, role = "user", kind = "tool_result", toolUseId = "call-finish", text = """{"visibility":"silent"}"""),
    ) + listOfNotNull(noticeText?.let { Item("n1#0", seq = 5, role = "system", kind = "notice", text = it) })

    private fun activityOf(items: List<Item>): SupervisionActivity {
        val lines = chatLines(items.map(::LineItem)).lines
        val projected = AssistantConversation.project(
            lines,
            items,
            folding = BackgroundFolding(rounds = true),
            collaborationRoles = true,
        )
        return projected.supervisionActivities.values.distinctBy { it.input.id }.singleOrNull()
            ?: error("Expected one supervision activity for $items, got ${projected.supervisionActivities}")
    }

    @Test fun crossLocaleInterruptedNoticesMapSupervisionRoundToStoppedNeverHandled() {
        // The hub's transcript notices in server/internal/i18n/locales/*/hub-transcript_text.json: en, zh-Hans, ja.
        // The CJK forms are written as Unicode escapes so this source stays ASCII-only.
        val interrupted = listOf("Interrupted", "\u5DF2\u4E2D\u65AD", "\u4E2D\u65AD\u3057\u307E\u3057\u305F")
        for (notice in interrupted) {
            val activity = activityOf(supervisionRound(notice))
            assertFalse("${notice}: a finished round is not live", activity.live)
            assertTrue("${notice}: Interrupted must map to Stopped (failed), never Handled", activity.failed)
            assertTrue("${notice}: an interrupted round stays fail-visible, not silently folded away", activity.promoted)
        }
        // A normal finished round without an interrupt notice stays Handled (failed == false), so the assertion is not vacuous.
        val done = activityOf(supervisionRound(null))
        assertFalse("a quiet completed round is Handled, not Stopped", done.failed)
    }

    @Test fun ownerReplyRoundStaysVisibleWhenASupervisionRoundIsAbsorbedIntoIt() {
        val items = listOf(
            Item("u1#0", seq = 1, role = "user", kind = "text", text = "Please check the release", clientMsgId = "c1"),
            Item(
                id = "s1#0", seq = 2, role = "user", kind = "text", text = "Supervision check",
                injected = Injected(kind = "system", state = "supervise", line = "Supervision", level = "triage"),
            ),
            Item("a1#0", seq = 3, role = "assistant", kind = "text", text = "Release is ready."),
        )
        val lines = chatLines(items.map(::LineItem)).lines
        val projected = AssistantConversation.project(
            lines,
            items,
            folding = BackgroundFolding(rounds = true),
            supervisingConversation = true,
            collaborationRoles = true,
        )
        val foregroundIds = projected.foreground.flatMap { line ->
            when (line) {
                is ChatLine.Row -> listOfNotNull(line.row.item?.id)
                else -> listOf(line.id)
            }
        }
        assertTrue("owner input remains visible: $foregroundIds", "u1#0" in foregroundIds)
        assertTrue("owner reply round remains visible: $foregroundIds", "a1#0" in foregroundIds)
        assertFalse("owner reply is not swallowed into the background record", projected.background.any { it.id == "a1#0" || it.id == "w-a1#0" })
    }

    @Test fun policyRefusalStaysASystemLineAndNeverBecomesAnOwnerBubble() {
        val refusal = Item(
            id = "r1#0", seq = 2, role = "system", kind = "notice", text = "The model refused this request.",
            modelRefusal = ModelRefusal("model_refusal_fallback", "primary-model", "fallback-model", scope = "session", text = "refused"),
        )
        assertFalse("a policy refusal is never an owner bubble", isOwnMessage(refusal))
        assertNull("a system refusal carries no user message source", sourceOf(refusal))
        val items = listOf(
            Item("u1#0", seq = 1, role = "user", kind = "text", text = "Go"),
            refusal,
            Item("a1#0", seq = 3, role = "assistant", kind = "text", text = "Done."),
        )
        val lines = chatLines(items.map(::LineItem)).lines
        val projected = AssistantConversation.project(
            lines,
            items,
            folding = BackgroundFolding(rounds = true),
            collaborationRoles = true,
        )
        val row = projected.foreground.filterIsInstance<ChatLine.Row>().firstOrNull { it.row.item?.id == "r1#0" }
        assertNotNull("the refusal notice stays visible in the foreground", row)
        assertEquals("r1#0", row!!.row.item?.id)
        assertTrue("the refusal row is not an owner input", row.row.item?.item?.role == "system")
    }

    @Test fun injectedActionRefusalStaysVisibleOnceWithoutDetachingBackgroundRound() {
        val refusedText = "Persona stopped an action. Nothing ran."
        val refused = Item(
            id = "ref2#0", seq = 2, role = "user", kind = "text", text = refusedText, queued = true,
            injected = Injected(kind = "system", state = "refused", line = refusedText),
        )
        assertFalse("an injected action refusal is never an owner bubble", isOwnMessage(refused))
        val items = listOf(
            Item(
                id = "s1#0", seq = 1, role = "user", kind = "text", text = "Supervision check",
                source = persona.core.contracts.MessageSource("supervision"),
                injected = Injected(kind = "system", state = "supervise", line = "Supervision", level = "triage"),
            ),
            refused,
            Item(
                id = "t3#0", seq = 3, role = "assistant", kind = "tool_use", toolUseId = "call-finish",
                toolName = "mcp__persona__supervision_finish",
                toolInput = buildJsonObject { put("visibility", "silent") },
            ),
            Item("r4#0", seq = 4, role = "user", kind = "tool_result", toolUseId = "call-finish", text = """{"visibility":"silent"}"""),
            Item("a5#0", seq = 5, role = "assistant", kind = "text", text = "Quiet background wrap-up."),
        )
        val lines = chatLines(items.map(::LineItem)).lines
        val projected = AssistantConversation.project(
            lines,
            items,
            folding = BackgroundFolding(rounds = true, unified = true),
            inline = true,
            supervisingConversation = true,
        )
        assertEquals("refused action notice appears exactly once in foreground",
            1, projected.foreground.count { it.id == "ref2#0" })
        assertTrue("refused action notice never enters background",
            projected.background.none { it.id == "ref2#0" })
        assertFalse("subsequent background reply stays folded in its supervision round",
            projected.foreground.any { it.id == "a5#0" })
        val folded = projected.foreground
            .mapNotNull { (it as? ChatLine.Extra)?.payload as? persona.core.domain.tasks.BackgroundRound }
            .single()
        assertEquals("bg-s1#0", folded.id)
        assertTrue("folded round keeps post-refusal reply", folded.lines.any { it.id == "a5#0" })
        assertTrue("folded round excludes the visible refusal row", folded.lines.none { it.id == "ref2#0" })
    }

    @Test fun supervisionFallbackBodyStripsRawSelfClosingAndPairedMarkersAndKeepsOwnerWords() {
        val raw = "Supervision from an older hub\n<persona-supervision level=\"triage\" />\nCheck the fictional task."
        assertNull("an older frame is not parsed as the structured supervision prompt", parseSupervisionPrompt(raw))
        val item = Item(
            "s1#0", 1, role = "user", kind = "text", text = raw,
            injected = Injected(kind = "system", state = "supervise", line = "Supervision", level = "triage"),
        )
        val injected = injectedOf(item)
        assertTrue("the older frame is still recognized as supervision", injected?.kind == "system" && injected.state == "supervise")
        // SupervisionActivityDetails renders messageModel(raw).plain as the fallback body after stripping markers.
        val fallback = messageModel(raw).plain
        assertFalse("raw supervision marker is stripped from the fallback body: $fallback", "persona-supervision" in fallback)
        assertTrue("the fallback body keeps the text before the marker: $fallback", "Supervision from an older hub" in fallback)
        assertTrue("the fallback body keeps the owner-relevant words: $fallback", "Check the fictional task." in fallback)

        val selfClosingRound = "Round words\n<persona-supervision-round />\nMore owner words"
        val cleanedRound = stripSupervisionMarkers(messageModel(selfClosingRound).plain)
        assertFalse("round marker is stripped", "persona-supervision" in cleanedRound)
        assertTrue("words before the round marker stay", "Round words" in cleanedRound)
        assertTrue("words after the round marker stay", "More owner words" in cleanedRound)

        val paired = "Before paired\n<persona-supervision level=\"triage\">internal frame body</persona-supervision>\nAfter paired"
        val cleanedPaired = stripSupervisionMarkers(paired)
        assertFalse("paired supervision block is stripped", "persona-supervision" in cleanedPaired)
        assertFalse("paired internal body does not leak", "internal frame body" in cleanedPaired)
        assertTrue("words before the paired block stay", "Before paired" in cleanedPaired)
        assertTrue("words after the paired block stay", "After paired" in cleanedPaired)

        val inline = "Start <persona-supervision level=\"info\" /> end"
        val cleanedInline = stripSupervisionMarkers(inline)
        assertFalse("inline self-closing marker is stripped", "persona-supervision" in cleanedInline)
        assertTrue("inline surrounding words stay", "Start" in cleanedInline && "end" in cleanedInline)

        val quoted = "A <persona-supervision note=\"a > b\" /> B"
        val cleanedQuoted = stripSupervisionMarkers(quoted)
        assertFalse("quoted attribute does not leak its suffix", "b\" />" in cleanedQuoted)
        assertFalse("quoted attribute marker is stripped", "persona-supervision" in cleanedQuoted)
        assertTrue("words around the quoted marker stay", "A" in cleanedQuoted && "B" in cleanedQuoted)
        val plainQuoted = messageModel(quoted).plain
        assertFalse("quoted marker does not leak through plain fallback text", "b\" />" in plainQuoted)
        assertFalse("quoted marker is stripped from plain fallback text", "persona-supervision" in plainQuoted)
        val directSingle = ProtocolCompatibility.stripInternalTags(quoted, "")
        assertFalse("internalTagSingle matches quoted attributes", "persona-supervision" in directSingle)
        assertFalse("internalTagSingle leaves no quoted suffix", "b\" />" in directSingle)
        val singleQuoted = "A <persona-action note='a > b' /> B"
        val directSingleQuote = ProtocolCompatibility.stripInternalTags(singleQuoted, "")
        assertFalse("internalTagSingle matches single-quoted attributes", "persona-action" in directSingleQuote)
        assertFalse("internalTagSingle leaves no single-quoted suffix", "b' />" in directSingleQuote)
        val quotedBlock = "A <persona-supervision note=\"a > b\">body</persona-supervision> B"
        val directBlock = ProtocolCompatibility.stripInternalTags(quotedBlock, "")
        assertFalse("internalTagBlock matches quoted attributes", "persona-supervision" in directBlock)
        assertFalse("internalTagBlock removes the paired body", "body" in directBlock)

        assertEquals("plain text without markers is unchanged", "No markers\n\nkept as written", stripSupervisionMarkers("No markers\n\nkept as written"))
    }

    @Test(timeout = 2_000) fun supervisionMarkersHandleLargeQuotedInputsWithoutStackOverflow() {
        val longUnclosed = "<persona-supervision " + "\"a\" ".repeat(7000) + "note=\"unclosed /> owner prose"
        assertTrue("unclosed fixture is at least 24 KiB", longUnclosed.length >= 24 * 1024)
        assertEquals("long unclosed quote text is returned unchanged", longUnclosed, stripSupervisionMarkers(longUnclosed))
        assertEquals(longUnclosed, ProtocolCompatibility.stripInternalTags(longUnclosed, ""))
        assertEquals(longUnclosed, ProtocolCompatibility.stripSupervisionTags(longUnclosed, ""))
        val longClosed = "A <persona-supervision " + "k=\"v\" ".repeat(4500) + "/> B"
        assertTrue("closed fixture is at least 24 KiB", longClosed.length >= 24 * 1024)
        val cleaned = stripSupervisionMarkers(longClosed)
        assertEquals("A  B", cleaned)
        assertFalse(cleaned.contains("persona-supervision"))
        assertEquals("A  B", ProtocolCompatibility.stripInternalTags(longClosed, ""))
        assertEquals("A  B", ProtocolCompatibility.stripSupervisionTags(longClosed, ""))
        assertEquals("A  B", stripSupervisionMarkers("A <persona-supervision level=\"triage\" /> B"))
        assertEquals("A  B", stripSupervisionMarkers("A <persona-supervision/> B"))
        assertEquals("A  B", stripSupervisionMarkers("A <persona-supervision note='a > b' /> B"))
        assertEquals("A  B", stripSupervisionMarkers("A <persona-supervision note=\"it's > fine\" /> B"))
        assertEquals("A  B", stripSupervisionMarkers("A <persona-supervision note=\"a > b\">body</persona-supervision> B"))
    }

    @Test(timeout = 2_000) fun repeatedSupervisionTagsAndUnclosedQuotesUpTo128KiBFinishLinearly() {
        val unit = "<persona-supervision>"
        val repeatedOpen = unit.repeat((128 * 1024) / unit.length)
        assertEquals("", stripSupervisionMarkers(repeatedOpen))
        assertEquals("", ProtocolCompatibility.stripSupervisionTags(repeatedOpen, ""))
        val unclosedUnit = "<persona-supervision a=\""
        val repeatedUnclosed = unclosedUnit.repeat((128 * 1024) / unclosedUnit.length)
        assertEquals(repeatedUnclosed, stripSupervisionMarkers(repeatedUnclosed))
        assertEquals(repeatedUnclosed, ProtocolCompatibility.stripSupervisionTags(repeatedUnclosed, ""))
        val oddQuotes = "<persona-supervision a=\"" + unclosedUnit.repeat(((128 * 1024) / unclosedUnit.length) - 1) + ">"
        assertTrue(stripSupervisionMarkers(oddQuotes).length <= oddQuotes.length)
    }

    @Test(timeout = 3_000) fun supervisionMarkerStrippingScalesLinearlyFrom64To256KiB() {
        val unit = "<persona-supervision>"
        for (kb in listOf(64, 128, 256)) {
            val text = unit.repeat((kb * 1024) / unit.length)
            val started = System.nanoTime()
            val cleaned = stripSupervisionMarkers(text)
            val elapsedMs = (System.nanoTime() - started) / 1_000_000
            assertEquals("", cleaned)
            println("supervision marker scan ${kb}KiB: ${elapsedMs}ms")
            assertTrue("${kb}KiB scan took ${elapsedMs}ms", elapsedMs < 1_500)
        }
    }

    @Test fun selfClosingSupervisionTagKeepsOwnerProseAndOrphanClosingTagIsStripped() {
        val text = "A <persona-supervision /> OWNER PROSE <persona-supervision>BLOCK_BODY</persona-supervision> B"
        val cleaned = stripSupervisionMarkers(text)
        assertTrue("OWNER PROSE stays", "OWNER PROSE" in cleaned)
        assertFalse("paired block body is removed", "BLOCK_BODY" in cleaned)
        assertFalse("no supervision marker remains", "persona-supervision" in cleaned)
        val orphan = "A <persona-supervision /> B </persona-supervision> C"
        val cleanedOrphan = stripSupervisionMarkers(orphan)
        assertFalse("self-closing and orphan closing tags are stripped", "persona-supervision" in cleanedOrphan)
        assertTrue("A", "A" in cleanedOrphan)
        assertTrue("B", "B" in cleanedOrphan)
        assertTrue("C", "C" in cleanedOrphan)
    }

    @Test fun supervisionWordMentionWithoutTagsIsReturnedVerbatim() {
        val raw = "  leading spaces\n\n\nA prose sentence mentions persona-supervision and Persona-Supervision only.\n\n  trailing spaces  "
        assertEquals("untagged text with the word is returned exactly", raw, stripSupervisionMarkers(raw))
        val actionOnly = "A <persona-action view=\"v\" action=\"a\">{\"values\":{}}</persona-action> B"
        assertEquals("other internal tags are not supervision markers", actionOnly, stripSupervisionMarkers(actionOnly))
    }

    @Test fun structuredSupervisionPromptStillStripsRoundMarkersFromSections() {
        val raw = listOf(
            "\uD83D\uDCCB \u7763\u529E\uFF1A\u4F60\u6D3E\u51FA\u53BB\u7684\u4EFB\u52A1\u6709 1 \u4E2A\u8981\u4F60\u5904\u7406",
            "\uFF08\u8FD9\u662F Persona \u7684\u7763\u529E\u6D88\u606F\uFF0C\u4E0D\u662F\u7528\u6237\u53D1\u7684\u3002\uFF09",
            "<persona-supervision level=\"triage\" />",
            "<persona-supervision-round />",
            "1. \u4EFB\u52A1\u300CExample\u300D\uFF08todo_1\uFF0Csignal=check\uFF09\uFF1Aprogress",
            "   \u5B83\u8BF4\uFF1A",
            "   <persona-supervision-round />",
            "   owner words",
        ).joinToString("\n")
        val parsed = requireNotNull(parseSupervisionPrompt(raw))
        assertEquals(1, parsed.size)
        val report = parsed.single().sections.single { it.kind == persona.core.domain.tasks.SupervisionTask.SectionKind.Report }
        assertFalse("round marker is stripped from section text", "<persona-supervision" in report.text)
        assertTrue(report.text.contains("owner words"))
    }
}
