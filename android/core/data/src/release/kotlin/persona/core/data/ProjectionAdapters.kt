package persona.core.data

import java.time.Instant
import kotlinx.serialization.json.JsonObject
import persona.core.contracts.FeedItem
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.HubPreferenceSet
import persona.core.domain.inbox.InboxBar
import persona.core.domain.inbox.InboxGroup
import persona.core.domain.inbox.InboxItem
import persona.core.domain.inbox.InboxListResult
import persona.core.domain.inbox.InboxListSettings
import persona.core.domain.tasks.AssistantEntries
import persona.core.domain.tasks.Triage
import persona.core.inbox.InboxSnapshot

/** The compiler removes the entire branch, including argument evaluation, before shrinking. */
object ProjectionAdapters {
    const val enabled = false
    fun entries(conversation: String, main: String?, todos: List<Todo>, sessions: List<Session>, cards: List<Interaction>,
        plans: Map<String, TaskPlan>, feed: List<FeedItem>, now: Long, restored: Map<String, Long>, hierarchy: Boolean,
        local: AssistantEntries) = Unit
    fun triageGroups(todos: List<Todo>, sessions: List<Session>, cards: List<Interaction>, now: Long, restored: Map<String, Long>) = Unit
    fun triage(todo: Todo, sessions: Map<SessionKey, Session>, now: Long, local: Triage) = Unit
    fun deepLinks(url: String, count: Int, profiles: () -> List<Pair<String, List<String>>>, decision: () -> JsonObject?) = Unit
    internal fun needsYou(raw: List<Session>, cards: List<Interaction>, mutes: HubPreferenceSet, viewed: List<Session>) = Unit
    fun search(query: String, sessions: List<Session>, covered: Set<String?>, machines: Map<String, String>,
        pins: Set<String>, now: Instant, local: List<Session>, limit: Int) = Unit
    fun inbox(items: List<InboxItem>, snapshot: InboxSnapshot, settings: InboxListSettings, list: InboxListResult,
        displayed: List<InboxGroup>, chosen: String, doneDays: Int?, bar: InboxBar.Bar) = Unit
}
