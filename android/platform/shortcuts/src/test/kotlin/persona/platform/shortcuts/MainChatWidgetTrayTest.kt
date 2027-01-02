package persona.platform.shortcuts

import android.content.Context
import android.content.res.Configuration
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Delegate
import persona.core.contracts.FeedItem
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanTask
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.AssistantInboxDraft
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantSnapshot
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.tasks.Asker
import persona.core.domain.tasks.TrayNeedsYouRow
import persona.core.navigation.HubLinks
import persona.core.navigation.HubPage
import persona.core.navigation.InboxItemRoute
import persona.core.navigation.TodoDetailRoute
import java.time.Instant
import java.util.Locale

/**
 * The main chat widget's "Needs you" is the in-app tray's (#23995): its number and banner come from the same projection
 * ([persona.core.domain.tasks.trayNeedsYou]), so a task waiting for the owner's go-live approval shows on the home screen
 * as it does in the app, and the banner opens that very row.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class MainChatWidgetTrayTest {
    private val context: Context get() = ApplicationProvider.getApplicationContext()
    private val at = "2026-11-10T08:00:00Z"
    private val now = Instant.parse("2026-11-10T09:30:00Z").toEpochMilli()
    private val mainKey = SessionKey("hub", "main-chat")
    private val main = Session("hub", "main-chat", assistant = true, status = "idle", lastText = "Done for today.")
    private val manager = AssistantManagerChoice.Choice()

    @After fun tearDown() = MainChatWidgetStore.clear(context)

    private fun todo(id: String, title: String, extra: String) = JsonCodec.decodeFromString(Todo.serializer(), """
        {"id":"$id","title":"$title","origin":"main-chat","created_at":"$at","updated_at":"$at",
         "agents":[{"machine_id":"box","session_id":"worker-$id","linked_at":"$at"}]$extra}
    """.trimIndent())

    private val goLive = todo("live", "Ship the photo importer",
        ""","delivery":{"state":"merged","gate":"Approve the go-live","unblock":"user"}""")
    private val plan = TaskPlan("plan-1", "main-chat", listOf(PlanTask(title = "Draft the outline")), "open", at)
    private val inbox = AssistantInboxDraft("lark-1", "Team chat", InboxSuggestion(kind = "reply", text = "On it."))
    private val own = Interaction("own-1", "hub", "main-chat", kind = "question", summary = "Which day suits you?", createdAt = at)

    private fun build(
        tray: MainChatTray?,
        interactions: List<Interaction> = emptyList(),
        resources: android.content.res.Resources = context.resources,
    ) = MainChatWidgetState.build(
        paired = true,
        assistant = AssistantSnapshot(mainSession = mainKey, conversations = listOf(main)),
        sessions = listOf(main),
        interactions = interactions,
        resources = resources,
        tray = tray,
        now = now,
        manager = manager,
    )

    private fun localized(tag: String): Context = context.createConfigurationContext(
        Configuration(context.resources.configuration).apply { setLocale(Locale.forLanguageTag(tag)) })

    @Test fun aGoLiveApprovalIsNeedsYouOnTheWidgetAsInTheApp() {
        val tray = MainChatTray(todos = listOf(goLive))
        val snapshot = build(tray)
        assertEquals(MainChatPhase.NeedsYou, snapshot.phase)
        assertEquals(1, snapshot.pendingCount)
        val pending = snapshot.pending!!
        assertEquals(MainChatPendingTarget.Todo, pending.target)
        assertEquals("live", pending.targetId)
        assertEquals("Waiting on you: Ship the photo importer", pending.title)
        // the same projection the tray reads gives the same number and the same first row
        val tray2 = MainChatWidgetState.mainTrayNeedsYou(mainKey, main, listOf(main), emptyList(), tray, now, manager)
        assertEquals(tray2.count, snapshot.pendingCount)
        assertEquals("task:live", (tray2.first as TrayNeedsYouRow.Task).key)
    }

    @Test fun withoutTheTasksStoreItStillCountsCardsOnly() {
        // what the widget did before #23995, and still does where a hub group has no tasks store
        val snapshot = build(tray = null)
        assertEquals(MainChatPhase.Idle, snapshot.phase)
        assertEquals(0, snapshot.pendingCount)
        assertNull(snapshot.pending)
    }

    @Test fun nothingWaitingIsIdleWithNoBanner() {
        val snapshot = build(MainChatTray())
        assertEquals(MainChatPhase.Idle, snapshot.phase)
        assertEquals(0, snapshot.pendingCount)
        assertNull(snapshot.pending)
    }

    @Test fun countsEveryKindAndLeadsWithTheTraysFirstRow() {
        val message = FeedItem("feed-1", "main-chat", at, "message", body = buildJsonObject {
            put("item_id", "mail-1"); put("title", "Reply to the landlord"); put("draft", "Tuesday works.")
        })
        val tray = MainChatTray(todos = listOf(goLive), plans = listOf(plan), feeds = mapOf("main-chat" to listOf(message)),
            inboxDrafts = listOf(inbox))
        val snapshot = build(tray, interactions = listOf(own))
        // own card, plan, go-live decision, Inbox draft, feed draft
        assertEquals(5, snapshot.pendingCount)
        assertEquals(MainChatPendingTarget.Request, snapshot.pending?.target)
        assertEquals("own-1", snapshot.pending?.id)
        // a card put off for later leaves the count, as in the tray
        assertEquals(4, build(tray.copy(later = setOf("feed-1")), interactions = listOf(own)).pendingCount)
    }

    @Test fun aCardPassedUpFromADirectionIsOnTheWidgetAsInTheApp() {
        val lead0 = Session(machineId = "hub", sessionId = "garden", title = "Garden", cwd = "/", state = "needs_you", status = "blocked",
            assistant = true, manager = main.manager, spaceName = "yard")
        val up = Interaction("budget", "hub", "garden", kind = "question", delegate = Delegate(reason = "Only the owner knows."),
            manager = main.manager, createdAt = at)
        fun shown(card: Interaction, mutes: AgentPreferences = AgentPreferences(), lead: Session = lead0, askers: List<Session> = emptyList()) =
            MainChatWidgetState.mainTrayNeedsYou(mainKey, main, listOf(main, lead), listOf(card),
                MainChatTray(mutes = mutes, askers = askers.associate { it.key to Asker.of(it) }), now, manager)
        assertEquals(listOf("budget"), shown(up).own.map { it.id })
        assertEquals(1, shown(up).count)
        assertEquals(0, shown(up.copy(delegating = true)).count)
        assertEquals(0, shown(up.copy(delegate = null)).count)
        // a direction the owner muted, alone or with its space, or an Agent-folder rule hides keeps its cards to itself
        assertEquals(0, shown(up, AgentPreferences(sessions = listOf("hub/garden"))).count)
        assertEquals(0, shown(up, AgentPreferences(spaces = listOf("hub/yard"))).count)
        assertEquals(1, shown(up, AgentPreferences(spaces = listOf("hub/yard"), allowed = setOf("hub/garden"))).count)
        assertEquals(0, shown(up, lead = lead0.copy(hiddenByDirectory = true)).count)
        val helper = up.copy(sessionId = "helper", foldedUnder = "garden")
        assertEquals(1, shown(helper).count)
        assertEquals(0, shown(helper, askers = listOf(Session("hub", "helper", hiddenByDirectory = true))).count)
        assertEquals(0, shown(helper, askers = listOf(Session("hub", "helper", sessionHidden = true))).count)
    }

    /** Nothing is known of who asked: that something waits, and the way to it, but not what (#51926). */
    @Test fun aCardOfAnAskerNobodyKnowsYetShowsNoWords() {
        val card = Interaction("budget", "box", "helper", sessionTitle = "SECRET", kind = "question", summary = "SECRET", foldedUnder = "garden", foldedUnderMachineId = "hub",
            delegate = Delegate(reason = "SECRET"), createdAt = at)
        val garden = Session("hub", "garden", assistant = true, status = "idle")
        fun widget(askers: Map<SessionKey, Asker>?, mutes: AgentPreferences = AgentPreferences()) = MainChatWidgetState.build(
            paired = true, assistant = AssistantSnapshot(mainSession = mainKey, conversations = listOf(main)), sessions = listOf(main, garden),
            interactions = listOf(card), resources = context.resources, tray = MainChatTray(mutes = mutes, askers = askers), now = now, manager = manager)
        val unknown = widget(emptyMap())
        assertEquals(1 to "Has a question", unknown.pendingCount to unknown.pending?.title)
        assertEquals("budget" to SessionKey("box", "helper"), unknown.pending!!.let { it.id to SessionKey(it.machineId, it.sessionId) })
        assertEquals(false, unknown.toString().contains("SECRET"))
        val helper = SessionKey("box", "helper")
        assertEquals(1 to "SECRET", widget(mapOf(helper to Asker(hidden = false))).let { it.pendingCount to it.pending?.title })
        for ((why, got) in listOf(
            "hidden, as its last row said" to widget(mapOf(helper to Asker(hidden = true))),
            "hidden, as an earlier run knew" to widget(mapOf(helper to Asker(hidden = true, current = false))),
            "muted by itself" to widget(emptyMap(), AgentPreferences(sessions = listOf("box/helper"))),
            "its space is muted" to widget(mapOf(helper to Asker.of(Session("box", "helper", spaceName = "yard"))), AgentPreferences(spaces = listOf("box/yard"))),
            "what was kept is not read yet" to widget(null),
        )) assertEquals(why, 0 to null, got.pendingCount to got.pending)
    }

    /** A start with the rows of the last run: neither the tray's inputs nor their lack let the banner say what a session asks. */
    @Test fun aKeptRowGivesTheBannerNoWords() {
        val solo = Session("box", "solo", title = "SECRET", state = "needs_you", status = "blocked", manager = main.manager, startedByPersona = true)
        val card = Interaction("own", "box", "solo", sessionTitle = "SECRET", kind = "question", summary = "SECRET", manager = main.manager, createdAt = at)
        fun widget(tray: MainChatTray?) = MainChatWidgetState.build(paired = true, assistant = AssistantSnapshot(mainSession = mainKey, conversations = listOf(main)),
            sessions = listOf(main, solo), interactions = listOf(card), resources = context.resources, tray = tray, now = now, manager = manager)
        val owner = manager.shown ?: "assistant"
        for ((why, tray) in listOf("the hub has given no list" to MainChatTray(rowsDecide = false), "what was kept is not read yet" to MainChatTray(askers = null, rowsDecide = false), "no inputs" to null))
            assertEquals("$why ($owner)", false, widget(tray).toString().contains("SECRET"))
        assertEquals("counted without the inputs too", 1 to "Has a question", widget(null).let { it.pendingCount to it.pending?.title })
        assertEquals(1 to "Has a question", widget(MainChatTray(rowsDecide = false)).let { it.pendingCount to it.pending?.title })
        assertEquals(1 to "SECRET", widget(MainChatTray(askers = mapOf(solo.key to Asker.of(solo)), rowsDecide = false)).let { it.pendingCount to it.pending?.title })
        assertEquals("known to be hidden", 0, widget(MainChatTray(askers = mapOf(solo.key to Asker(hidden = true, current = false)), rowsDecide = false)).pendingCount)
    }

    /** The stored widget stands in until the app is there: it does not say again what another session asked. */
    @Test fun aStoredBannerSaysNothingOfAnotherSession() {
        fun stored(session: SessionKey, target: MainChatPendingTarget = MainChatPendingTarget.Request) = MainChatWidgetState.withoutOthersWords(MainChatWidgetSnapshot(
            paired = true, phase = MainChatPhase.NeedsYou, mainSession = mainKey, pendingCount = 1,
            pending = MainChatPendingItem("c", session.machineId, session.sessionId, false, "permission", "SECRET", target)), context.resources).pending!!.title
        assertEquals("Waiting for your approval", stored(SessionKey("box", "helper")))
        assertEquals("the main conversation's own", "SECRET", stored(mainKey))
        assertEquals("a to-do is the owner's own list", "SECRET", stored(mainKey, MainChatPendingTarget.Todo))
    }

    @Test fun eachRowOpensItsOwnPlace() {
        val todoLink = SurfaceLinks.pending(context, build(MainChatTray(todos = listOf(goLive))).pending!!).data.toString()
        assertEquals("persona://open/todos/live", todoLink)
        assertEquals(HubLinks.Result.Page(HubPage.Screen(TodoDetailRoute("live"))), HubLinks.parse(todoLink, emptyList()))

        val inboxLink = SurfaceLinks.pending(context, build(MainChatTray(inboxDrafts = listOf(inbox))).pending!!).data.toString()
        assertEquals("persona://open/inbox/lark-1", inboxLink)
        assertEquals(HubLinks.Result.Page(HubPage.Screen(InboxItemRoute("lark-1"))), HubLinks.parse(inboxLink, emptyList()))

        val planPending = build(MainChatTray(plans = listOf(plan))).pending!!
        assertEquals(MainChatPendingTarget.Chat, planPending.target)
        assertEquals("Plan to start: Draft the outline", planPending.title)
        assertEquals(SurfaceLinks.mainChat(context, mainKey).data, SurfaceLinks.pending(context, planPending).data)

        val card = build(MainChatTray(), interactions = listOf(own)).pending!!
        assertEquals(SurfaceLinks.conversation(context, mainKey, true, "own-1").data, SurfaceLinks.pending(context, card).data)
    }

    @Test fun theBannerKeepsItsTargetAcrossARestart() {
        val snapshot = build(MainChatTray(todos = listOf(goLive)))
        val restored = MainChatWidgetStore.decode(MainChatWidgetStore.encode(snapshot, "pairing-1"), "pairing-1")
        assertEquals(snapshot, restored)
        // a snapshot saved before #23995 has no target: it is a card, as it was
        val legacy = """{"pairing":"p","paired":true,"phase":"needs_you","pending_count":1,
            "pending":{"id":"ix","machine_id":"hub","session_id":"main-chat","kind":"question","title":"Q"}}"""
        assertEquals(MainChatPendingTarget.Request, MainChatWidgetStore.decode(legacy, "p")?.pending?.target)
    }

    @Test fun theBannerSpeaksEveryLanguage() {
        val cases = mapOf(
            "en" to listOf("Waiting on you: Ship the photo importer", "Plan to start: Draft the outline", "Draft to send: Team chat", "A draft is ready to send"),
            "zh-Hans" to listOf("待你确认：Ship the photo importer", "待开始的计划：Draft the outline", "待发送：Team chat", "有草稿待发送"),
            "ja" to listOf("対応待ち：Ship the photo importer", "開始待ちのプラン：Draft the outline", "送信待ち：Team chat", "送信待ちの下書きがあります"),
        )
        for ((tag, expected) in cases) {
            val res = localized(tag).resources
            assertEquals(tag, expected[0], build(MainChatTray(todos = listOf(goLive)), resources = res).pending?.title)
            assertEquals(tag, expected[1], build(MainChatTray(plans = listOf(plan)), resources = res).pending?.title)
            assertEquals(tag, expected[2], build(MainChatTray(inboxDrafts = listOf(inbox)), resources = res).pending?.title)
            assertEquals(tag, expected[3], build(MainChatTray(inboxDrafts = listOf(inbox.copy(title = ""))), resources = res).pending?.title)
        }
    }
}
