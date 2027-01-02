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
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import persona.core.contracts.FeedItem
import persona.core.contracts.Injected
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.PersonalTodoItem
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.TaskAddress
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoAnswerDeliveryRecord
import persona.core.contracts.generated.TodoAskAnswered
import persona.core.contracts.generated.TodoBoardDue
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
import persona.core.domain.tasks.TodoDueSection
import persona.core.domain.tasks.TrayNeedsYou
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubPreferenceSet
import persona.core.contracts.generated.ExtensionGraphComponent
import persona.core.contracts.generated.InboxStoredSources
import persona.core.hub.OkHttpHubConnection
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.UsageAccount
import persona.core.domain.StarPromptEvent
import persona.core.domain.StarPromptState
import persona.core.domain.StarPromptStep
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

/** Capture only published snapshots and the original Kotlin decisions. No native result returns to the caller. */
object ProjectionAdapters {
    @Volatile var enabled = BuildConfig.COMPARE_PROJECTIONS
        internal set
    internal val worker = ShadowProjectionWorker()
    private val attention = ShadowNeedsYouAdapter(worker)
    private val search = ShadowSessionSearchAdapter(worker)
    private val inbox = ShadowInboxAdapter(worker)
    private val entries = ShadowEntriesAdapter(worker)
    private val triage = ShadowTriageAdapter(worker)
    private val links = ShadowDeepLinksAdapter(worker)
    private val sides = ShadowSideFoldAdapter(worker)
    private val actions = ShadowCardActionsAdapter(worker)
    private val models = ShadowModelNamesAdapter(worker)
    private val counts = ShadowCountsViewAdapter(worker)
    private val tools = ShadowToolNamesAdapter(worker)
    private val presentation = ShadowLinkPermissionAdapter(worker)
    private val navigation = ShadowNavigationAdapter(worker)
    private val usage = ShadowUsageWindowsAdapter(worker)
    private val language = ShadowReplyLanguageAdapter(worker)
    private val notices = ShadowInjectedAdapter(worker)
    private val prompts = ShadowStarPromptAdapter(worker)
    private val agents = ShadowAgentNamesAdapter(worker)
    private val rewind = ShadowRewindAdapter(worker)
    private val forward = ShadowForwardAdapter(worker)
    private val times = ShadowTimeRuleAdapter(worker)
    private val graphs = ShadowGraphLayoutAdapter(worker)
    private val sources = ShadowInboxSourcesAdapter(worker)
    private val details = ShadowSessionInfoAdapter(worker)
    private val bots = ShadowAgentBotsAdapter(worker)
    private val passedUp = ShadowPassedUpCardsAdapter(worker)
    private val due = ShadowDueGroupsAdapter(worker)
    private val approvals = ShadowApprovalPolicyAdapter(worker)
    private val writes = ShadowTodoWritesAdapter(worker)
    private val tokens = ShadowTokenCountAdapter(worker)
    private val sidebar = ShadowSidebarChatsAdapter(worker)
    private val fields = ShadowChatSearchAdapter(worker)
    private val icons = ShadowFileKindsAdapter(worker)
    private val answers = ShadowAnswerStepAdapter(worker)
    private val rounds = ShadowBackgroundFoldAdapter(worker)
    private val sort = ShadowSortOrderAdapter(worker)

    fun answerStep(card: Interaction, action: AnswerAction, draft: AnswerDraft, context: AnswerContext, local: AnswerResult) =
        answers.observe(card, action, draft, context, local)
    fun backgroundFold(snapshot: persona.core.contracts.api.ChatSnapshot, projection: ChatSnapshot,
        folding: BackgroundFolding, collaborationRoles: Boolean, local: AssistantConversation) =
        rounds.observe(snapshot, projection, folding, collaborationRoles, local)
    fun sortOrder(input: AgentListAdapter.Input, local: AgentListResult) = sort.observe(input, local)

    fun sidebarChats(snapshot: persona.core.contracts.api.AssistantSnapshot, filtered: Boolean, orthogonal: Boolean,
        main: Session?, directions: List<Session>, pinned: List<Session>, others: List<Session>,
        groups: List<persona.core.domain.ConversationGroupSection<Session>>, recent: List<Session>, limit: Int) =
        sidebar.observe(snapshot, filtered, orthogonal, main, directions, pinned, others, groups, recent, limit)
    fun chatSearch(item: Item, local: List<Pair<String, String>>) = fields.observe(item, local)
    fun fileIcon(name: String, attachment: Boolean, icon: String) = icons.sample(name, attachment, icon)

    fun approvalPolicy(entry: AnswerEntry, kind: String, locked: Boolean, actions: List<AvailableAction>) =
        approvals.observe(entry, kind, locked, actions)
    fun tokenCount(count: Long, label: String) = tokens.sample(count, label)
    fun todoReply(op: String, reply: TodoAskAnswered, local: TaskAnswerDelivery) = writes.reply(op, reply, local)
    fun todoRefusal(op: String, error: HubCodedFailure?, local: TodoAnswerDeliveryRecord) = writes.refusal(op, error, local)
    fun todoPending(address: TaskAddress, op: String, ref: String?, local: TodoAnswerDeliveryRecord?) =
        writes.settlement(address, op, ref, local)
    fun todoSettlement(event: TodoSendStateEvent, local: TodoAnswerDeliveryRecord) =
        writes.settlement(null, event.clientOpId, null, local)

    fun botLine(bot: AgentBot, local: AgentBotLine?) = bots.line(bot, local)
    fun botOrder(input: List<AgentBot>, rows: List<AgentBot>) = bots.order(input, rows)
    fun passedUpCards(main: String?, manager: String?, sessions: List<Session>, pending: List<Interaction>,
        from: PassedUpFrom, local: TrayNeedsYou) = passedUp.observe(main, local.conversation, manager,
        AssistantManagerChoice.current.value, sessions, pending, from, local.own, local.asking)
    fun dueTasks(delegate: TasksApi): TasksApi = ShadowDueTasks(delegate, due)
    fun dueWait(boundary: String?, now: Instant) = due.waitStep(boundary, now, 0)
    fun personalDue(board: TodoBoardDue, shown: List<PersonalTodoItem>, narrowed: Boolean,
        sections: () -> List<TodoDueSection<PersonalTodoItem>>) = due.personal(board, shown, narrowed, sections)

    fun graphLayout(graph: ExtensionGraphComponent, folded: Set<String>?, read: () -> ObservedGraphLayout) =
        graphs.observe(graph, folded, read)
    fun inboxSources(larkOffered: Boolean, mailOffered: Boolean, stored: InboxStoredSources?, lark: Boolean, mail: Boolean) =
        sources.observe(larkOffered, mailOffered, stored, lark, mail)
    fun sessionActions(delegate: ChatActions, connection: HubConnection): ChatActions =
        if (connection is OkHttpHubConnection)
            ShadowSessionActions(delegate, details, { connection.serverFeatures.value }, connection::request)
        else delegate

    fun editEligibility(session: Session, item: Item, readOnly: Boolean, sending: Boolean, queued: Boolean,
        assistant: Boolean, hasImages: Boolean, imageOnly: Boolean, local: RewindEligibility) =
        rewind.edit(session, item, readOnly, sending, queued, assistant, hasImages, imageOnly, local)
    fun branchView(items: List<Item>, feed: List<FeedItem>, tails: List<TailBranch>, payloads: Map<String, ConversationBranch>,
        selection: SelectedBranch?, local: BranchViewState) = rewind.view(items, feed, tails, selection,
        selection?.let { payloads[it.branchId] }, local)
    fun forwardWrite(xml: String, block: () -> ObservedForwardBlock?) = forward.write(xml, block)
    fun forwardRead(text: String, count: Int, parsed: () -> ObservedForwardRead?) = forward.read(text, count, parsed)
    fun chatTime(time: Instant, now: Instant, zone: ZoneId, unit: TimeUnit?, count: Int) =
        times.observe(ProjectionKind.ChatTime, time, now, zone, unit, count.toLong())
    fun agentTime(time: Instant, now: Instant, unit: TimeUnit, count: Long) =
        times.observe(ProjectionKind.AgentTime, time, now, ZoneId.systemDefault(), unit, count)

    fun injected(text: String, local: Injected?) = notices.observe(text, local)
    fun starPrompt(before: StarPromptState, event: StarPromptEvent, now: Long, step: StarPromptStep) =
        prompts.observe(before, event, now, step)
    fun executionName(kind: String, label: String?, local: String) = agents.observe(ProjectionKind.ExecutionName, kind, label, local)
    fun sessionName(kind: String, label: String?, local: String) = agents.observe(ProjectionKind.SessionName, kind, label, local)

    internal fun sidebarAlias(raw: String, local: String) = navigation.alias(raw, local)
    internal fun restoredSidebarKeys(keys: List<String>) = navigation.restored(keys)
    fun sidebarVisibility(count: Int, enabled: Set<String>, omitted: Set<String>, read: () -> ObservedSidebar) =
        navigation.visibility(count, enabled, omitted, read)
    fun usageWindows(accounts: List<UsageAccount>, now: Instant, live: List<UsageAccount>) = usage.observe(accounts, now, live)
    fun replyLanguage(text: String, fullSize: Int, hint: String?, locale: String, offered: Boolean) =
        language.observe(text, fullSize, hint, locale, offered)

    internal fun countsViews(before: KeptCountsViews, event: CountsViewEvent, after: KeptCountsViews) =
        counts.observe(before, event, after)
    internal fun countsRoster(before: KeptCountsViews, hub: String, features: Set<String>, roster: ManagerRoster, after: KeptCountsViews) =
        counts.roster(before, hub, features, roster, after)
    fun toolNames(name: String, input: JsonElement?) = tools.observe(name, input)
    fun linkRouting(url: String, decision: () -> ObservedLink) = presentation.link(url, decision)
    fun permissionTitle(decision: () -> ObservedTitle?) = presentation.title(decision)

    fun sideFold(rows: List<AgentSession>, listed: List<AgentSession>, hierarchy: Boolean) = sides.rows(rows, listed, hierarchy)
    fun sidePanel(parent: Session?, children: List<Session>, held: List<Session>, local: SideRollup) =
        sides.panel(parent, children, held, local)
    fun cardRoutes(cards: List<Interaction>, sideFold: Boolean) = sides.routes(cards, sideFold)
    fun cardActions(card: Interaction, localDiscard: Boolean) = actions.interaction(card, localDiscard)
    fun decisionCards(todos: List<Todo>, leaders: Set<String>, manager: String?) = actions.decisions(todos, leaders, manager)
    fun modelCompact(full: String) = models.compact(full)
    fun replyModel(answered: String, picked: String?) {
        models.display(answered)
        if (picked != null) models.same(picked, answered)
    }

    fun entries(conversation: String, main: String?, todos: List<Todo>, sessions: List<Session>, cards: List<Interaction>,
        plans: Map<String, TaskPlan>, feed: List<FeedItem>, now: Long, restored: Map<String, Long>, hierarchy: Boolean,
        local: AssistantEntries) = entries.observe(conversation, main, todos, sessions, cards, plans, feed, now, restored, hierarchy, local)

    fun triageGroups(todos: List<Todo>, sessions: List<Session>, cards: List<Interaction>, now: Long, restored: Map<String, Long>) =
        triage.groups(todos, sessions, cards, now, restored)

    fun triage(todo: Todo, sessions: Map<SessionKey, Session>, now: Long, local: Triage) {
        triage.observe(todo, sessions.values, now, local)
        triage.related(todo)
    }

    fun deepLinks(url: String, count: Int, profiles: () -> List<Pair<String, List<String>>>, decision: () -> JsonObject?) =
        links.observe(url, count, profiles, decision)

    internal fun needsYou(raw: List<Session>, cards: List<Interaction>, mutes: HubPreferenceSet, viewed: List<Session>) =
        attention.observe(raw, cards, mutes, viewed)

    fun search(query: String, sessions: List<Session>, covered: Set<String?>, machines: Map<String, String>,
        pins: Set<String>, now: Instant, local: List<Session>, limit: Int) =
        search.observe(query, sessions, covered, machines, pins, now, local, limit)

    fun inbox(items: List<InboxItem>, snapshot: InboxSnapshot, settings: InboxListSettings, list: InboxListResult,
        displayed: List<InboxGroup>, chosen: String, doneDays: Int?, bar: InboxBar.Bar) =
        inbox.observe(items, snapshot.interactions, snapshot.sessions, snapshot.mutes, settings, list, displayed, chosen, doneDays, bar)
}
