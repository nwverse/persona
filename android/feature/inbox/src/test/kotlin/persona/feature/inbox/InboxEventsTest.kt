package persona.feature.inbox

import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.longOrNull
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import androidx.test.ext.junit.runners.AndroidJUnit4
import persona.core.contracts.InboxChainEntry
import persona.core.contracts.InboxChainLink
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.InboxSuggestionAttempt
import persona.core.contracts.JsonCodec
import persona.core.contracts.inboxEventFields
import persona.core.domain.inbox.InboxItem
import persona.core.domain.inbox.buildInboxList
import persona.core.domain.inbox.InboxListSettings
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.navigation.ChatRoute
import persona.core.navigation.RouteSource
import java.time.Instant
import java.time.ZoneOffset
import java.util.Locale
import persona.core.inbox.*

/** The shared phase-1 fixture (every state, made-up data) as the list's records, the way the data layer reads them. */
internal fun phase1Records(): List<InboxRecord> {
    val text = requireNotNull(InboxEventsTest::class.java.classLoader?.getResource("inbox/phase1.json")).readText()
    return JsonCodec.parseToJsonElement(text).jsonObject.getValue("items").jsonArray.map { it.jsonObject.record() }
}

private fun JsonObject.str(key: String): String? = (get(key) as? JsonPrimitive)?.contentOrNull

private fun JsonObject.record(): InboxRecord {
    val event = inboxEventFields(this)
    val lark = get("lark") as? JsonObject
    val mail = get("mail") as? JsonObject
    return InboxRecord(
        InboxItem(str("id")!!, str("account").orEmpty(), str("kind").orEmpty(), str("title").orEmpty(), str("sender"),
            str("preview").orEmpty(), str("summary"), str("tier"), str("updated_at"), str("done_at"),
            status = event.status, urgent = event.urgent),
        sourceLabel = str("account_name").orEmpty(), feedId = lark?.str("feed_id"), startPosition = lark?.str("start_position")?.toLongOrNull(),
        count = str("count")?.toIntOrNull() ?: 0, source = str("source").orEmpty(),
        mail = mail?.let { m -> InboxMailRef(m.str("account_id")!!, uids = m["uids"]!!.jsonArray.mapNotNull { (it as JsonPrimitive).longOrNull }) },
        isGroup = lark?.str("is_group")?.toBoolean(), event = event,
    )
}

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class InboxEventsTest {
    private val records = phase1Records().associateBy { it.item.id }
    private fun record(id: String) = records.getValue(id)

    @Test fun theListSectionsByStatusWithWorkingBetweenNeedsYouAndFyi() {
        val list = buildInboxList(records.values.map { it.item }, settings = InboxListSettings(expanded = setOf("action", "fyi", "noise", "done")))
        assertEquals(listOf("action", "working", "fyi", "noise", "done"), list.groups.map { it.id })
        assertEquals(listOf("lark:oc_demo1:100", "lark:oc_demo2:200", "mail:a1:contract:88", "lark:oc_demo6:600"),
            list.groups.first().rows.map { it.id })
        assertEquals(listOf("lark:oc_demo3:300", "mail:a1:ci:77"), list.groups[1].rows.map { it.id })
        // Working items were triaged Needs you but are the AI's now: the badge counts only what needs the user.
        assertEquals(4, list.actionCount)
    }

    @Test fun rowsSayTheSuggestionOrWhereTheProcessingStands() {
        assertEquals(EventMark.Suggests(R.string.inbox_suggestion_reply, "可以，我周四下班前把报价发你。"), eventMark(record("lark:oc_demo1:100")))
        assertEquals(EventMark.Preparing, eventMark(record("lark:oc_demo2:200")))
        assertEquals(EventMark.Working(R.string.inbox_handling_waiting), eventMark(record("lark:oc_demo3:300")))
        assertEquals(EventMark.Working(R.string.inbox_handling_agent), eventMark(record("mail:a1:ci:77")))
        assertEquals(EventMark.Suggests(R.string.inbox_suggestion_agent, "对比新旧两版合同，列出改动的条款和风险"), eventMark(record("mail:a1:contract:88")))
        assertEquals(EventMark.Failed("处理超时了"), eventMark(record("lark:oc_demo6:600")))
        assertEquals(EventMark.Suggests(R.string.inbox_suggestion_conclusion, "周报里你负责的两项都按计划，不用回复。"), eventMark(record("lark:oc_demo7:700")))
        assertNull(eventMark(record("mail:a1:news:99")))
        assertNull(eventMark(record("lark:oc_demo9:900")))
        // Not urgent and still looking: only the section says so (Needs you without a mark).
        val looking = record("lark:oc_demo2:200").let { it.copy(item = it.item.copy(urgent = false)) }
        assertNull(eventMark(looking))
        assertEquals("第一行", firstLine("\n  第一行  \n第二行"))
    }

    @Test fun eachKindHasItsButtons() {
        fun s(kind: String, handback: Boolean = false) = InboxSuggestion(1, kind, "示例", handback = handback)
        assertEquals(SuggestionButtons(R.string.inbox_suggestion_send, true), suggestionButtons(s("reply")))
        assertEquals(SuggestionButtons(R.string.inbox_suggestion_start, true), suggestionButtons(s("agent")))
        assertEquals(SuggestionButtons(R.string.inbox_suggestion_ack, false), suggestionButtons(s("conclusion")))
        assertEquals(SuggestionButtons(R.string.inbox_suggestion_confirm, true), suggestionButtons(s("reply", handback = true)))
        assertEquals(SuggestionButtons(R.string.inbox_suggestion_confirm, true), suggestionButtons(s("unknown")))
        assertEquals(R.string.inbox_suggestion_handback, suggestionKindLabel(s("agent", handback = true)))
        // Edit sends the text only when it was changed.
        assertNull(confirmText(s("reply"), " 示例 "))
        assertNull(confirmText(s("reply"), "  "))
        assertEquals("改过的", confirmText(s("reply"), "改过的 "))
    }

    @Test fun eventAndNonEventChatRowsOpenTheCollapsedItemPage() {
        val pages = InboxItemPages()
        assertEquals(InboxEventRoute("lark:oc_demo1:100"), inboxRowPage(record("lark:oc_demo1:100"), pages))
        val old = record("lark:oc_demo1:100").copy(event = persona.core.contracts.InboxEventFields.None)
        assertEquals(InboxEventRoute("lark:oc_demo1:100"), inboxRowPage(old, pages))
        assertEquals(true, isInboxItemSelected(InboxEventRoute("x"), "x", null))
    }

    @Test fun chainEntriesGoWhereTheirLinksSay() {
        val chat = record("lark:oc_demo3:300")
        val byId = chat.event.chain.associateBy { it.id }
        assertEquals(ChainTarget.Page(LarkRoute("oc_demo3", "lark:oc_demo3:300", 300)), chainTarget(byId.getValue("c1"), chat))
        assertEquals(ChainTarget.Inline, chainTarget(byId.getValue("c2"), chat))
        assertEquals(ChainTarget.Page(ChatRoute("m1", "s-demo3", source = RouteSource.InboxItem("lark:oc_demo3:300"))), chainTarget(byId.getValue("c3"), chat))
        assertEquals(ChainTarget.Inline, chainTarget(byId.getValue("c4"), chat))
        assertEquals(ChainTarget.Page(LarkRoute("oc_demo3", "lark:oc_demo3:300", 305)), chainTarget(byId.getValue("c5"), chat))
        val mail = record("mail:a1:ci:77")
        assertEquals(ChainTarget.Page(MailRoute("mail:a1:ci:77", 77)), chainTarget(mail.event.chain.first(), mail))
        assertEquals(ChainTarget.Page(ChatRoute("m1", "s-demo4", source = RouteSource.InboxItem("mail:a1:ci:77"))), chainTarget(mail.event.chain.last(), mail))
        fun entry(link: InboxChainLink?, detail: String? = null) = InboxChainEntry("x", kind = "sent", link = link, detail = detail)
        assertEquals(ChainTarget.Url("https://example.com/pr/1"), chainTarget(entry(InboxChainLink("source", url = "https://example.com/pr/1")), chat))
        assertEquals(ChainTarget.Source, chainTarget(entry(InboxChainLink("source")), chat))
        assertEquals(ChainTarget.Item("mail:a1:review:55"), chainTarget(entry(InboxChainLink("item", id = "mail:a1:review:55")), chat))
        // A link this app does not know, or a session without its ids, opens what it can in place.
        assertEquals(ChainTarget.Inline, chainTarget(entry(InboxChainLink("later"), detail = "依据"), chat))
        assertEquals(ChainTarget.None, chainTarget(entry(InboxChainLink("session", machineId = "m1")), chat))
        // A position on an item with no chat (a connector's) opens its source page.
        assertEquals(ChainTarget.Source, chainTarget(entry(InboxChainLink("source", position = JsonPrimitive("3"))), mail))
        assertEquals(persona.core.designsystem.icons.PhIcons.Info, chainIcon("from_the_future", chat))
    }

    @Test fun aMailChainRouteKeepsTheUidItNames() {
        val mail = record("mail:a1:ci:77")
        val entry = InboxChainEntry("older", kind = "received", link = InboxChainLink("source", uid = 3))
        val target = chainTarget(entry, mail) as ChainTarget.Page
        val encoded = JsonCodec.encodeToJsonElement(MailRoute.serializer(), target.key as MailRoute).jsonObject
        assertEquals(JsonPrimitive(3L), encoded["uid"])
    }

    @Test fun aSavedMailRouteWithoutUidStillOpensTheItem() {
        val route = JsonCodec.decodeFromString(MailRoute.serializer(), """{"itemId":"mail:a1:ci:77"}""")
        assertEquals(MailRoute("mail:a1:ci:77"), route)
        assertNull(route.uid)
        assertEquals("persona.feature.inbox.MailRoute", MailRoute.serializer().descriptor.serialName)
        assertEquals(JsonObject(mapOf("itemId" to JsonPrimitive("mail:a1:ci:77"))),
            JsonCodec.encodeToJsonElement(MailRoute.serializer(), route))
    }

    @Test fun theChainFoldsToItsThreeNewestEntries() {
        val chain = record("lark:oc_demo3:300").event.chain
        assertEquals(listOf("c4", "c5", "c6"), shownChain(chain, expanded = false).map { it.id })
        assertEquals(chain, shownChain(chain, expanded = true))
        assertEquals(chain.take(2), shownChain(chain.take(2), expanded = false))
    }

    @Test fun chainTimesUseThe24HourClockInEveryLocale() {
        val now = Instant.parse("2026-11-05T12:00:00Z")
        val at = "2026-11-05T14:05:00Z"
        assertEquals("14:05", chainTime(at, Locale.US, now, ZoneOffset.UTC))
        assertEquals("14:05", chainTime(at, Locale.SIMPLIFIED_CHINESE, now, ZoneOffset.UTC))
        assertEquals("14:05", chainTime(at, Locale.JAPAN, now, ZoneOffset.UTC))
    }

    @Test fun chainTimesShowTheLocalizedShortDateBeforeToday() {
        val now = Instant.parse("2026-11-05T12:00:00Z")
        val at = "2026-11-04T14:05:00Z"
        assertEquals("Nov 4, 14:05", chainTime(at, Locale.US, now, ZoneOffset.UTC))
        assertEquals("11月4日 14:05", chainTime(at, Locale.SIMPLIFIED_CHINESE, now, ZoneOffset.UTC))
        assertEquals("11月4日 14:05", chainTime(at, Locale.JAPAN, now, ZoneOffset.UTC))
    }

    @Test fun chainTimesAreEmptyForMissingOrMalformedValues() {
        val now = Instant.parse("2026-11-05T12:00:00Z")
        assertEquals("", chainTime(null, Locale.US, now, ZoneOffset.UTC))
        assertEquals("", chainTime("not-a-time", Locale.US, now, ZoneOffset.UTC))
    }

    @Test fun chainTimeUsesTheInjectedZoneAndNowToChooseToday() {
        val now = Instant.parse("2026-11-05T00:30:00Z")
        val at = "2026-11-04T23:45:00Z"
        assertEquals("Nov 4, 23:45", chainTime(at, Locale.US, now, ZoneOffset.UTC))
        assertEquals("01:45", chainTime(at, Locale.US, now, ZoneOffset.ofHours(2)))
    }

    @Test fun suggestionAttemptPresentationAndRetryRulesAlignWithServerStates() {
        val reply = InboxSuggestion(version = 2L, kind = "reply", text = "Original draft")
        val attempts = listOf(
            InboxSuggestionAttempt(version = 1L, status = "sent", text = "Old v1"),
            InboxSuggestionAttempt(version = 2L, status = "failed", retryable = true, text = "Edited draft", retryAfter = 10),
        )
        assertEquals(2L, suggestionAttemptFor(reply, attempts)?.version)
        assertNull(suggestionAttemptFor(reply.copy(handback = true), attempts))
        assertNull(suggestionAttemptFor(reply.copy(kind = "agent"), attempts))
        assertNull(suggestionAttemptFor(reply.copy(version = 3L), attempts))

        val retryable = suggestionAttemptPresentation(reply, attempts[1])
        assertEquals(SuggestionAttemptKind.FailedRetryable, retryable.kind)
        assertEquals("Edited draft", retryable.displayText)
        assertTrue(retryable.canRetry)
        assertEquals(10, retryable.retryAfterSeconds)
        assertEquals("Edited draft", retryConfirmText(reply, attempts[1]))
        assertNull(retryConfirmText(reply, attempts[1].copy(text = "  Original draft  ")))

        val sending = suggestionAttemptPresentation(reply, InboxSuggestionAttempt(version = 2L, status = "sending", text = "Edited draft"))
        assertEquals(SuggestionAttemptKind.Sending, sending.kind)
        assertFalse(sending.canRetry)

        val unknown = suggestionAttemptPresentation(reply, InboxSuggestionAttempt(version = 2L, status = "unknown", text = ""))
        assertEquals(SuggestionAttemptKind.Unknown, unknown.kind)
        assertEquals("Original draft", unknown.displayText)
        assertFalse(unknown.canRetry)

        val terminal = suggestionAttemptPresentation(reply, attempts[1].copy(retryable = false, retryAfter = 0))
        assertEquals(SuggestionAttemptKind.FailedTerminal, terminal.kind)
        assertFalse(terminal.canRetry)
        assertFalse(terminal.canRecover)
        assertNull(terminal.retryAfterSeconds)

        val targetChanged = suggestionAttemptPresentation(
            reply,
            attempts[1].copy(retryable = false, code = REPLY_TARGET_CHANGED_CODE, retryAfter = 0),
        )
        assertEquals(SuggestionAttemptKind.FailedTargetChanged, targetChanged.kind)
        assertEquals("Edited draft", targetChanged.displayText)
        assertEquals(R.string.inbox_suggestion_attempt_target_changed_hint, targetChanged.hintLabel)
        assertFalse(targetChanged.canRetry)
        assertTrue(targetChanged.canRecover)
        assertNull(targetChanged.retryAfterSeconds)
        // Even if retryable were set on reply_target_changed, direct retry stays disabled while recovery stays enabled.
        val targetChangedRetryable = suggestionAttemptPresentation(
            reply,
            attempts[1].copy(retryable = true, code = REPLY_TARGET_CHANGED_CODE),
        )
        assertEquals(SuggestionAttemptKind.FailedTargetChanged, targetChangedRetryable.kind)
        assertFalse(targetChangedRetryable.canRetry)
        assertTrue(targetChangedRetryable.canRecover)
        // Done item or non-failed status does not offer target-change recovery; mail target conflict stays terminal.
        val targetChangedDone = suggestionAttemptPresentation(
            reply,
            attempts[1].copy(retryable = false, code = REPLY_TARGET_CHANGED_CODE),
            itemDone = true,
        )
        assertEquals(SuggestionAttemptKind.FailedTerminal, targetChangedDone.kind)
        assertFalse(targetChangedDone.canRecover)
        assertFalse(
            suggestionAttemptPresentation(
                reply,
                attempts[1].copy(status = "unknown", retryable = false, code = REPLY_TARGET_CHANGED_CODE),
            ).canRecover,
        )
        val mailTargetChanged = suggestionAttemptPresentation(
            reply,
            attempts[1].copy(retryable = false, code = "mail_reply_target_changed"),
        )
        assertEquals(SuggestionAttemptKind.FailedTerminal, mailTargetChanged.kind)
        assertFalse(mailTargetChanged.canRecover)

        val doneItem = suggestionAttemptPresentation(reply, attempts[1], itemDone = true)
        assertEquals(SuggestionAttemptKind.FailedTerminal, doneItem.kind)
        assertFalse(doneItem.canRetry)
        assertFalse(doneItem.canRecover)

        val sent = suggestionAttemptPresentation(reply, InboxSuggestionAttempt(version = 2L, status = "sent", text = "Sent draft"))
        assertEquals(SuggestionAttemptKind.Sent, sent.kind)
        assertNull(sent.hintLabel)
        assertFalse(sent.canRetry)

        assertFalse(isUncertainReplyFailure(HubFailure(HubError.RateLimited, status = 429, delivered = "none")))
        assertFalse(isUncertainReplyFailure(HubFailure(HubError.Server, status = 400)))
        assertFalse(isUncertainReplyFailure(HubFailure(HubError.Protocol, status = 400)))
        assertFalse(isUncertainReplyFailure(HubFailure(HubError.Protocol, delivered = "none")))
        assertFalse(isUncertainReplyFailure(HubFailure(HubError.NoNetwork)))
        assertFalse(isUncertainReplyFailure(IllegalArgumentException("pair a hub first")))
        assertTrue(isUncertainReplyFailure(HubFailure(HubError.Server, status = 502, code = "assistant_in_doubt", delivered = "unknown")))
        assertTrue(isUncertainReplyFailure(HubFailure(HubError.Timeout)))
        assertTrue(isUncertainReplyFailure(HubFailure(HubError.Protocol)))
        assertTrue(isUncertainReplyFailure(HubFailure(HubError.Protocol, status = 200)))
        assertTrue(isUncertainReplyFailure(SerializationException("2xx response decode failed")))
        assertTrue(isUncertainReplyFailure(IllegalStateException("dropped")))

        val base = record("lark:oc_demo1:100")
        val withAttempt = base.copy(
            event = base.event.copy(
                suggestionAttempts = listOf(InboxSuggestionAttempt(version = 2L, status = "failed", retryable = true, text = "Edited preview line\nSecond line")),
            ),
        )
        assertEquals(EventMark.Suggests(R.string.inbox_suggestion_reply, "Edited preview line"), eventMark(withAttempt))
    }

    @Test fun localUncertainAttemptStoreReconcilesAgainstBaselineAttempt() {
        val store = LocalUncertainAttemptStore()
        val unknown = InboxSuggestionAttempt(version = 2L, status = "unknown", retryable = false, text = "Edited")
        val oldFailed = InboxSuggestionAttempt(version = 2L, status = "failed", retryable = true, text = "Edited", at = "2026-11-18T13:00:00Z")
        val newerFailed = oldFailed.copy(at = "2026-11-18T13:01:00Z")

        // Initial send lock (baseline = null) clears as soon as any failed attempt arrives.
        store.lock("item-1", null, 2L, unknown, baselineAttempt = null)
        assertEquals("unknown", resolveEffectiveSuggestionAttempt("item-1", null, 2L, null, store.snapshot.value)?.status)
        assertEquals(oldFailed, resolveEffectiveSuggestionAttempt("item-1", null, 2L, oldFailed, store.snapshot.value))
        store.reconcile("item-1", null, 2L, oldFailed)
        assertTrue(store.snapshot.value.uncertain.isEmpty())

        // Retry lock (baseline = oldFailed) holds on identical oldFailed, clears on newerFailed.
        store.lock("item-1", null, 2L, unknown, baselineAttempt = oldFailed)
        assertEquals("unknown", resolveEffectiveSuggestionAttempt("item-1", null, 2L, oldFailed, store.snapshot.value)?.status)
        store.reconcile("item-1", null, 2L, oldFailed)
        assertEquals(1, store.snapshot.value.uncertain.size)
        assertEquals(newerFailed, resolveEffectiveSuggestionAttempt("item-1", null, 2L, newerFailed, store.snapshot.value))
        store.reconcile("item-1", null, 2L, newerFailed)
        assertTrue(store.snapshot.value.uncertain.isEmpty())

        // Manager isolation and tray snapshot check: m-2 lock does not lock assistant on the same hub id.
        val m2Record = InboxRecord(
            InboxItem(InboxItemKey.of("item-1", "m-2"), title = "M2"),
            event = persona.core.contracts.InboxEventFields(suggestion = InboxSuggestion(2L, "reply", "Hi")),
            manager = "m-2",
        )
        val assistantRecord = InboxRecord(
            InboxItem("item-1", title = "Assistant"),
            event = persona.core.contracts.InboxEventFields(suggestion = InboxSuggestion(2L, "reply", "Hi")),
            manager = "assistant",
        )
        store.lock(m2Record.item.id, m2Record.manager, 2L, unknown, baselineAttempt = null)
        assertTrue(store.snapshot.value.isLocked(m2Record, 2L))
        assertFalse(store.snapshot.value.isLocked(assistantRecord, 2L))
        assertFalse(store.snapshot.value.isLocked(m2Record, 3L))

        // Clearing an item removes only that manager's item locks.
        store.lock("item-2", null, 1L, unknown.copy(version = 1L), baselineAttempt = null)
        store.clearItem(m2Record.item.id, m2Record.manager)
        assertFalse(store.snapshot.value.isLocked(m2Record, 2L))
        assertEquals("unknown", store.snapshot.value.uncertain[suggestionAttemptLockKey("item-2", null, 1L)]?.attempt?.status)
    }
}
