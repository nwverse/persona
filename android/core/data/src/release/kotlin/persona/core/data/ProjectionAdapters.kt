package persona.core.data

import java.time.Instant
import java.time.ZoneId
import java.util.concurrent.TimeUnit
import persona.core.contracts.ConversationBranch
import persona.core.contracts.Item
import persona.core.contracts.TailBranch
import persona.core.domain.rewind.BranchViewState
import persona.core.domain.rewind.RewindEligibility
import persona.core.domain.rewind.SelectedBranch
import persona.core.contracts.FeedItem
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.TaskAddress
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoAnswerDeliveryRecord
import persona.core.contracts.generated.TodoAskAnswered
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.AnswerResult
import persona.core.domain.lines.ChatSnapshot
import persona.core.domain.sort.AgentListResult
import persona.core.domain.tasks.AssistantConversation
import persona.core.domain.tasks.BackgroundFolding
import persona.core.domain.answer.AvailableAction
import persona.core.domain.sort.AgentBotLine
import persona.core.domain.tasks.PassedUpFrom
import persona.core.domain.tasks.TrayNeedsYou
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubPreferenceSet
import persona.core.contracts.generated.InboxStoredSources
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.UsageAccount
import persona.core.domain.counts.CountsViewEvent
import persona.core.domain.counts.KeptCountsViews
import persona.core.domain.inbox.InboxBar
import persona.core.domain.inbox.InboxGroup
import persona.core.domain.inbox.InboxItem
import persona.core.domain.inbox.InboxListResult
import persona.core.domain.inbox.InboxListSettings
import persona.core.domain.sort.AgentSession
import persona.core.domain.sort.SideRollup
import persona.core.domain.tasks.AssistantEntries
import persona.core.domain.tasks.Triage
import persona.core.inbox.InboxSnapshot

/** The compiler removes the entire branch, including argument evaluation, before shrinking. */
object ProjectionAdapters {
    const val enabled = false
    fun answerStep(card: Interaction, action: AnswerAction, draft: AnswerDraft, context: AnswerContext, local: AnswerResult) = Unit
    fun backgroundFold(snapshot: persona.core.contracts.api.ChatSnapshot, projection: ChatSnapshot,
        folding: BackgroundFolding, collaborationRoles: Boolean, local: AssistantConversation) = Unit
    fun sortOrder(input: AgentListAdapter.Input, local: AgentListResult) = Unit
    fun sidebarChats(snapshot: persona.core.contracts.api.AssistantSnapshot, filtered: Boolean, orthogonal: Boolean,
        main: Session?, directions: List<Session>, pinned: List<Session>, others: List<Session>,
        groups: List<persona.core.domain.ConversationGroupSection<Session>>, recent: List<Session>, limit: Int) = Unit
    fun fileIcon(name: String, attachment: Boolean, icon: String) = Unit
    fun approvalPolicy(entry: AnswerEntry, kind: String, locked: Boolean, actions: List<AvailableAction>) = Unit
    fun tokenCount(count: Long, label: String) = Unit
    fun todoReply(op: String, reply: TodoAskAnswered, local: TaskAnswerDelivery) = Unit
    fun todoRefusal(op: String, error: HubCodedFailure?, local: TodoAnswerDeliveryRecord) = Unit
    fun todoPending(address: TaskAddress, op: String, ref: String?, local: TodoAnswerDeliveryRecord?) = Unit
    fun todoSettlement(event: TodoSendStateEvent, local: TodoAnswerDeliveryRecord) = Unit
    fun botLine(bot: AgentBot, local: AgentBotLine?) = Unit
    fun botOrder(input: List<AgentBot>, rows: List<AgentBot>) = Unit
    fun passedUpCards(main: String?, manager: String?, sessions: List<Session>, pending: List<Interaction>,
        from: PassedUpFrom, local: TrayNeedsYou) = Unit
    fun dueTasks(delegate: TasksApi): TasksApi = delegate
    fun dueWait(boundary: String?, now: Instant) = Unit
    fun inboxSources(larkOffered: Boolean, mailOffered: Boolean, stored: InboxStoredSources?, lark: Boolean, mail: Boolean) = Unit
    fun sessionActions(delegate: ChatActions, connection: HubConnection): ChatActions = delegate
    fun editEligibility(session: Session, item: Item, readOnly: Boolean, sending: Boolean, queued: Boolean,
        assistant: Boolean, hasImages: Boolean, imageOnly: Boolean, local: RewindEligibility) = Unit
    fun branchView(items: List<Item>, feed: List<FeedItem>, tails: List<TailBranch>, payloads: Map<String, ConversationBranch>,
        selection: SelectedBranch?, local: BranchViewState) = Unit
    fun chatTime(time: Instant, now: Instant, zone: ZoneId, unit: TimeUnit?, count: Int) = Unit
    fun agentTime(time: Instant, now: Instant, unit: TimeUnit, count: Long) = Unit
    internal fun sidebarAlias(raw: String, local: String) = Unit
    internal fun restoredSidebarKeys(keys: List<String>) = Unit
    fun usageWindows(accounts: List<UsageAccount>, now: Instant, live: List<UsageAccount>) = Unit
    internal fun countsViews(before: KeptCountsViews, event: CountsViewEvent, after: KeptCountsViews) = Unit
    internal fun countsRoster(before: KeptCountsViews, hub: String, features: Set<String>, roster: ManagerRoster, after: KeptCountsViews) = Unit
    fun sideFold(rows: List<AgentSession>, listed: List<AgentSession>, hierarchy: Boolean) = Unit
    fun sidePanel(parent: Session?, children: List<Session>, held: List<Session>, local: SideRollup) = Unit
    fun cardRoutes(cards: List<Interaction>, sideFold: Boolean) = Unit
    fun cardActions(card: Interaction, localDiscard: Boolean) = Unit
    fun decisionCards(todos: List<Todo>, leaders: Set<String>, manager: String?) = Unit
    fun modelCompact(full: String) = Unit
    fun replyModel(answered: String, picked: String?) = Unit
    fun entries(conversation: String, main: String?, todos: List<Todo>, sessions: List<Session>, cards: List<Interaction>,
        plans: Map<String, TaskPlan>, feed: List<FeedItem>, now: Long, restored: Map<String, Long>, hierarchy: Boolean,
        local: AssistantEntries) = Unit
    fun triageGroups(todos: List<Todo>, sessions: List<Session>, cards: List<Interaction>, now: Long, restored: Map<String, Long>) = Unit
    fun triage(todo: Todo, sessions: Map<SessionKey, Session>, now: Long, local: Triage) = Unit
    internal fun needsYou(raw: List<Session>, cards: List<Interaction>, mutes: HubPreferenceSet, viewed: List<Session>) = Unit
    fun search(query: String, sessions: List<Session>, covered: Set<String?>, machines: Map<String, String>,
        pins: Set<String>, now: Instant, local: List<Session>, limit: Int) = Unit
    fun inbox(items: List<InboxItem>, snapshot: InboxSnapshot, settings: InboxListSettings, list: InboxListResult,
        displayed: List<InboxGroup>, chosen: String, doneDays: Int?, bar: InboxBar.Bar) = Unit
}
