package persona.platform.shortcuts

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import persona.core.contracts.FeedItem
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.AssistantInboxDraft
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.tasks.Asker

/**
 * What the main conversation's Needs you is made of besides its sessions and cards (#23995): the selected hub group's
 * to-dos, plans and conversation feeds (the tasks store the chat page reads), the cards put off for later, the Inbox's
 * reply drafts, whether the hub folds sessions into a hierarchy, the to-dos restored from Shelved on this device, and
 * the owner's muted sessions and spaces with what is known of the sessions whose cards were passed up to the owner.
 * [MainChatWidget] feeds them to the same projection as the in-app tray ([persona.core.domain.tasks.trayNeedsYou]).
 */
data class MainChatTray(
    val todos: List<Todo> = emptyList(),
    val plans: Collection<TaskPlan> = emptyList(),
    val feeds: Map<String, List<FeedItem>> = emptyMap(),
    val later: Set<String> = emptySet(),
    val inboxDrafts: List<AssistantInboxDraft> = emptyList(),
    val hierarchy: Boolean = false,
    val restored: Map<String, Long> = emptyMap(),
    val mutes: AgentPreferences = AgentPreferences(),
    /** What is known of who asked ([persona.core.domain.tasks.TasksStore.askers]); null until what was kept of it is read. */
    val askers: Map<SessionKey, Asker>? = emptyMap(),
    /** Whether a listed session's row is the hub's word by itself; false where [askers] has what the hub's list says. */
    val rowsDecide: Boolean = true,
)

/** Where [MainChatTray] comes from: the app wires it to the selected group's tasks store and Inbox. */
interface MainChatTraySource {
    /** Null while no hub group with a tasks store is open: the widget then counts the cards alone. */
    val tray: StateFlow<MainChatTray?>

    /** Reads [conversation]'s feed (its plans and drafts), which no page may have read yet, and keeps it until the next call. */
    fun load(conversation: String)

    /** Reads the rows of [askers] ([MainChatWidgetState.passedUpAskers]), which the session list may leave out. */
    fun follow(askers: Set<SessionKey>) = Unit

    /** No tasks store (tests, a build without one). */
    object None : MainChatTraySource {
        override val tray: StateFlow<MainChatTray?> = MutableStateFlow(null)
        override fun load(conversation: String) = Unit
    }
}
