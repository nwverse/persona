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

/** The compiler removes the entire branch, including argument evaluation, before shrinking. */
object ProjectionAdapters {
    const val enabled = false
    internal fun needsYou(raw: List<Session>, cards: List<Interaction>, mutes: HubPreferenceSet, viewed: List<Session>) = Unit
    fun search(query: String, sessions: List<Session>, covered: Set<String?>, machines: Map<String, String>,
        pins: Set<String>, now: Instant, local: List<Session>, limit: Int) = Unit
    fun inbox(items: List<InboxItem>, snapshot: InboxSnapshot, settings: InboxListSettings, list: InboxListResult,
        displayed: List<InboxGroup>, chosen: String, doneDays: Int?, bar: InboxBar.Bar) = Unit
}
