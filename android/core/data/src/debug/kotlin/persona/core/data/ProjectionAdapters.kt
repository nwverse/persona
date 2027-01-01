package persona.core.data

import java.time.Instant
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.api.HubPreferenceSet
import persona.core.domain.inbox.InboxBar
import persona.core.domain.inbox.InboxGroup
import persona.core.domain.inbox.InboxItem
import persona.core.domain.inbox.InboxListResult
import persona.core.domain.inbox.InboxListSettings
import persona.core.inbox.InboxSnapshot

/** Capture only published snapshots and the original Kotlin decisions. No native result returns to the caller. */
object ProjectionAdapters {
    @Volatile var enabled = BuildConfig.COMPARE_PROJECTIONS
        internal set
    internal val worker = ShadowProjectionWorker()
    private val attention = ShadowNeedsYouAdapter(worker)
    private val search = ShadowSessionSearchAdapter(worker)
    private val inbox = ShadowInboxAdapter(worker)

    internal fun needsYou(raw: List<Session>, cards: List<Interaction>, mutes: HubPreferenceSet, viewed: List<Session>) =
        attention.observe(raw, cards, mutes, viewed)

    fun search(query: String, sessions: List<Session>, covered: Set<String?>, machines: Map<String, String>,
        pins: Set<String>, now: Instant, local: List<Session>, limit: Int) =
        search.observe(query, sessions, covered, machines, pins, now, local, limit)

    fun inbox(items: List<InboxItem>, snapshot: InboxSnapshot, settings: InboxListSettings, list: InboxListResult,
        displayed: List<InboxGroup>, chosen: String, doneDays: Int?, bar: InboxBar.Bar) =
        inbox.observe(items, snapshot.interactions, snapshot.sessions, snapshot.mutes, settings, list, displayed, chosen, doneDays, bar)
}
