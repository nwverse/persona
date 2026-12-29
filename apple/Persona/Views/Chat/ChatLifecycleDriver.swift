import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif
#if canImport(PersonaAgentSwitch)
import PersonaAgentSwitch
#endif

/// Lifecycle, environment wiring, and background observation drivers for `ChatView`.
extension ChatView {
    struct ChatHandlerSyncKey: Hashable {
        var key: SessionKey
        var shownKey: SessionKey
        var style: ChatStyle
        var hasHost: Bool
        var itemManager: String?
        var backgroundActivity: Bool
        var taskDetailByValue: Bool
        var splitPushID: ObjectIdentifier?
    }

    var handlerSyncKey: ChatHandlerSyncKey {
        ChatHandlerSyncKey(
            key: key,
            shownKey: shownKey,
            style: style,
            hasHost: host != nil,
            itemManager: itemManager,
            backgroundActivity: backgroundActivity,
            taskDetailByValue: taskDetailByValue,
            splitPushID: splitPush.map(ObjectIdentifier.init)
        )
    }

    @inline(never) func syncChatHandlers() {
        actions.set(handlers)
        overviewUI.setHandlers(
            openOutput: { t in
                if let out = t.outputFile { file = FileRef(group: key.group, machineID: key.machineID, path: out, cwd: model.latest(key)?.cwd) }
            },
            showInChat: { target in
                showSubagentInChat(target)
            },
            canShowInChat: { target in
                canShowSubagentInChat(target)
            }
        )
        _ = childOpener.set { [overviewUI] childKey in
            overviewUI.openDetail(.session(childKey), fromOverview: false)
        }
    }

    /// These row and menu actions capture the mounted chat (including its pin). Drop them when its page leaves.
    var releaseChatHandlers: () -> Void {
        { [actions, overviewUI, cardSources, menu] in
            actions.set(.init())
            overviewUI.onOpenOutput = nil
            overviewUI.onShowInChat = nil
            overviewUI.canShowInChat = nil
            cardSources.open = nil
            menu.fork = nil
            menu.selectable = { _ in false }
        }
    }


    @inline(never) func applyChatPageShell(_ base: AnyView) -> AnyView {
        // Every row's memo below (RowMemo) is this chat's: item ids repeat across chats (#372). Outermost, so the
        // sheets this page presents (a tool's detail) are inside it too.
        base
            .background { DismissReader(holder: dismissChat, release: releaseChatHandlers) }
            .background { SessionReviewMenuObserver(style: style, session: session, reviewModel: sessionReview) }
            .environment(\.rowMemoScope, RowMemo.scope(shownKey))
            // A tap on a word of a message looks it up while a text_lookup extension answers (#10977).
            .textLookupSurface(style == .assistant ? "chat" : "agent")
            .environment(\.assistantCardConversation, style == .assistant ? shownKey : nil)
            // Only this chat hands its lifted message to the page (a chat shown in a sheet from it draws its own).
            .environment(\.messageLiftHost, nil)
            // A pressed message, lifted over the whole page with its bar (#603); over the page around it where that
            // floats a bar over the chat (Persona's conversation, `MessageLiftHost`, #3188).
            .liftBlur(menu)
            .stackSegment()
            .overlay { if liftHost == nil { MessageLiftLayer(menu: menu) } }
            .devScreen(style == .assistant ? "assistant-chat" : "chat")
            .onChange(of: handlerSyncKey, initial: true) { _, _ in syncChatHandlers() }
            .onAppear { liftHost?.menu = menu }
            .onDisappear { if liftHost?.menu === menu { liftHost?.menu = nil } }
            .codexTakeoverDialogs(coordinator: takeoverCoordinator) { adopted in
                model.adopt(adopted)
                switchTo(adopted.key)
            }
            .stackSegment()
    }


    @inline(never) func applyChatActivityTasks(_ base: AnyView) -> AnyView {
        // AnyView between stages: the page's modifiers as one type were ~60 levels deep, and the runtime spent
        // about 100 ms building that type's metadata the first time the page drew (cold start, #1337). Each boundary
        // is the same type every time, so nothing below loses its identity or state. Split into sequential
        // `@inline(never)` stages so an unoptimized Debug build never stacks their frames together (#6735, `MainPagesStackTests`).
        base
        .task(id: "\(key.machineID)/\(key.sessionID)|\(session?.cwd ?? "")") { await loadGit() }
        #if canImport(PersonaAgentSwitch)
        .task(id: "\(key.path)|\(session?.isCompleteRow == true)") {
            guard style == .dev else { return }
            if model.agentSwitch.reopen(key, session: session, hubFeatures: model.features(key.group)) {
                await model.refreshSessionDetail(key, force: true)
            }
        }
        .task(id: EngineHistoryController.scopeKey(key: shownKey, history: session?.engineHistory)) {
            guard style == .dev else { return }
            engineHistory.syncScope(key: shownKey, history: session?.engineHistory)
        }
        .background {
            if style == .dev {
                AgentSwitchFollowWatcher(key: key) { next in switchTo(next) }
            }
        }
        #endif
        #if os(iOS)
        .task(id: "\(key.path)|\(session != nil)") { takeAgentMenuDestination() }
        #endif
        // A Workflow call the hub folded into a turn's work (#3436): observed in an isolated background driver from
        // `store.workflowFoldIndex` so `ChatView.body` neither scans `store.items` nor tracks workflow fold churn (#48751).
        .background {
            if viewing == nil, let runs = session?.workflows, !runs.isEmpty {
                ChatWorkflowFoldsDriver(store: store, key: shownKey, runs: runs, model: model)
            }
            ChatSessionPlanDriver(model: model, key: key, store: store)
        }
        .task(id: FeedScope(key: key, manager: feedManager)) {
            guard style == .assistant else { return }
            TasksStore.shared.load(key.sessionID, api: model.api(key.group)?.manager(feedManager))
            if key == model.assistantMain { TasksStore.shared.loadToday(key.sessionID) }
            #if DEBUG
            // `-showTaskDetail <todo id>` / `-showTaskBoard YES`: a task's detail or the board, for screenshots.
            if let id = UserDefaults.standard.string(forKey: "showTaskDetail") {
                // On the Sidebar layout's path (#13156) after the launch's first assistant switch, which empties that path.
                if taskDetailByValue { try? await Task.sleep(for: .seconds(2)) }
                TasksStore.shared.detailTask = id
            }
            if UserDefaults.standard.bool(forKey: "showTaskBoard") { TasksStore.shared.showBoard = true }
            #endif
        }
        // Left alone for a few seconds, the open chrome folds away by itself (the page goes back to being all chat).
        .stackSegment()
        .tabActiveTask(id: style == .dev && pane == .chat) {
            guard style == .dev, pane == .chat else { return }
            scratch.lastActivity = .now
            while !Task.isCancelled {
                try? await Task.sleep(for: .milliseconds(500))
                guard !Task.isCancelled else { return }
                if chrome.collapse == 0, !overviewUI.showOverview, !scratch.userDragging, !Self.somethingPresented,
                   Date.now.timeIntervalSince(scratch.lastActivity) >= Self.chromeIdleSeconds {
                    hideChrome()
                }
            }
        }
        .onChange(of: computerActivity, initial: true) { _, a in if let a { model.computerActivities[a.machine] = a } }
        .onChange(of: pane) { _, p in
            invalidateScrollWork()
            showChrome()
            // The chat's scroll view is rebuilt when you come back to it: start at the latest message.
            if p == .chat {
                scratch.scrollGesture.reset()
                visiblePlanCallID = nil
                position = ScrollPosition(edge: .top)
                settled = false
                setFollow { $0.follow() }
                settleAtEnd()
            }
        }
        // A different chat shown in place: its own cards decide whether another conversation needs you (#4348).
        .onChange(of: key) { _, _ in
            offeredNext = nil
            dock = QuestionDockState()
            scratch.scrollGesture.reset()
            scratch.olderPaging.reset()
            scratch.visibleLines.removeAll()
            visiblePlanCallID = nil
            editBranches.resetForSessionSwitch()
            #if os(iOS)
            menu.clearCopyToast()
            floatingChrome.resetForConversationSwitch()
            #endif
        }
        // Leaving the conversation (another agent shown in place, the page gone, or hidden in the shell: `onTabVisibility`)
        // leaves the phone's voice chat bound to it with the bar back to it at the top, and coming back takes the bar away
        // (docs/assistant/voice.md 6.5; #9887 one button: it no longer ends there).
        .onChange(of: key) { old, new in
            model.voice?.leave(old)
            model.voice?.returned(new)
        }
        .onTabVisibility(appear: { [key, model] in model.voice?.returned(key) }, disappear: { [key, model] in model.voice?.leave(key) })
        // The bar back to this conversation's voice chat tapped over a cover of this page (#9887: a full-screen picture,
        // the terminal): the cover goes, and the page showing again takes the bar away (`VoiceCalls.returnTo`).
        .onChange(of: model.voice?.isReturning(to: key) ?? false) { _, back in if back { closeCovers() } }
        .onChange(of: status) { _, st in if !st.isActive { Task { await loadGit() } } }
        .onChange(of: Self.timelineReloadFingerprint(assistant: style == .assistant,
                                                   backgroundActivity: backgroundActivity,
                                                   viewingBranchHistory: editBranches.viewingHistory,
                                                   policy: hubTimelinePolicy)) { _, _ in
            guard style == .assistant, !backgroundActivity, store.loadedOnce || !store.items.isEmpty else { return }
            let reloadKey = shownKey
            Task { await model.reload(reloadKey) }
            if hubTimelinePolicy != nil {
                TasksStore.shared.refreshTimelineMeta(reloadKey.sessionID, api: model.api(reloadKey.group))
            }
        }
        .stackSegment()
    }


    #if os(iOS)
    /// A page opened from a message covers the main chat even while its underlying view stays mounted.
    var coveredMainChat: Bool? {
        guard replySpeechContext != nil, style == .assistant, !backgroundActivity, key == model.assistantMain else { return nil }
        return link != nil || viewingImages != nil || file != nil || openedKnowledge != nil
            || hubSheet != nil || previewing || planOpen || showAssistantModel || readinessRoute != nil || showTodoDetail
    }
    #endif


    @inline(never) func applyChatEnvironmentAndTasks(_ base: AnyView) -> AnyView {
        base
        .environment(\.openFile, actions.openFile)
        .environment(\.openTurnReview, actions.openTurnReview)
        .environment(\.fileScope, FileScope(machine: key.machineRef, cwd: session?.cwd ?? ""))
        .environment(\.chatImages, store.images)
        .environment(\.viewImages, actions.viewImages)
        .environment(\.imageZoom, imageZoom)
        .environment(\.openTools, openTools)
        .stackSegment()
        // View on a completion notice (#25811): this Agent's background work, in its overview, once the page is up.
        .task(id: key) {
            guard let focus = AppModel.shared.takeOverviewRequest(for: key) else { return }
            try? await Task.sleep(for: .milliseconds(450))
            overviewUI.openOverview(focus: focus)
        }
        .environment(\.openLink, actions.openLink)
        .environment(\.openPort, actions.openPort)
        // Web links open in the in-app sheet (Feishu docs in the native reader); local paths open the machine's file viewer.
        .environment(\.openURL, actions.openURL)
        #if os(iOS)
        .onChange(of: coveredMainChat, initial: true) { _, covered in
            if let covered { replySpeechContext?.chatSheetOpen = covered }
        }
        #endif
        .stackSegment()
    }

    @inline(never) func applyChatLifecycleObservers(_ base: AnyView) -> AnyView {
        base
        .environment(\.attachImage, actions.attachImage)
        .environment(\.loadImage, actions.loadImage)
        .environment(\.loadFullText, actions.loadFullText)
        .environment(\.jumpToCardLine, actions.jumpToCardLine)
        #if os(iOS)
        .environment(\.starredChat, starredChatContext)
        .modifier(ReactionHost(hub: model.link(shownKey.group), key: shownKey, manager: feedManager,
                               history: store.history, enabled: style == .assistant && viewing == nil &&
                                   !backgroundActivity && !editBranches.viewingHistory && editBranches.activeEdit == nil))
        #endif
        #if os(iOS)
        .tabActiveTask(id: directionLinkRequest) {
            if let item = directionLinkRequest { await openDirectionMessageLink(item) }
        }
        .tabActiveTask(id: earlierHistoryRequest) {
            guard earlierHistoryRequest > 0, !store.showingEarlierHistory else { return }
            _ = await model.loadEarlierDirectionHistory(shownKey)
        }
        .tabActiveTask(id: EarlierFeedRead(showing: store.showingEarlierHistory, generation: store.clearGeneration, retry: earlierFeedRequest)) {
            if store.showingEarlierHistory { await loadEarlierDirectionFeed() }
        }
        #endif
        .onAppear(perform: appeared)
        .onChange(of: style.allowsSwipeQuotes(inHorizontalPager: inHorizontalShellPager) && !backgroundActivity,
                  initial: true) { _, enabled in
            if menu.swipeQuotes != enabled { menu.swipeQuotes = enabled }
        }
        // The same chat was already open (the app left on it) when its "Done" notification was tapped: no new entry.
        .onChange(of: model.latestAnswerFor) { _, k in
            guard style == .dev, k == key, entered, takeLatestAnswer() else { return }
            entry = .latestAnswer
            landEntry(currentLines())
        }
        // A hub link to a message of this chat, while it is open (#2696).
        .stackSegment()
        .onChange(of: model.messageJump) { _, _ in
            guard entered, takeMessageJump() else { return }
            landEntry(currentLines())
        }
        // The launcher's list behind this session's model menus (#3754): read once it can switch, kept for a while.
        .task(id: "\(SessionModes.switchesModel(session))|\(SessionModes.launcher(session))") {
            await RunningModelLists.shared.load(key, session)
        }
        // A refused send's Open Terminal: a dialog holds this session's terminal (#3752).
        .onChange(of: model.terminalAsk) { _, ask in
            guard let ask, ask == key else { return }
            model.terminalAsk = nil
            if session?.canTerminal == true { openTerminal() }
        }
        // Going to the background is the last chance before iOS may end the app: a cold relaunch (the dev chat is
        // restored, AppModel.rememberChat) then opens at the same line, not only after leaving the chat.
        .onChange(of: scenePhase) { _, phase in
            #if DEBUG
            if !backgroundActivity, phase == .inactive { scratch.inactiveTransitions += 1 }
            #endif
            if !backgroundActivity, phase == .background { rememberReadPosition() }
        }
        #if os(iOS)
        .onChange(of: questionReadRoute) { _, _ in updateQuestionReads() }
        #endif
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.willTerminateNotification)) { _ in
            rememberReadPosition()
        }
        .onTabVisibility(sceneAware: true, appear: {
            registerScrollCallbacks()
            scratch.presentationActive = true
            scratch.reading.beginVisit()
            if entry != nil { landEntry(currentLines()) }
        }, disappear: {
            scratch.presentationActive = false
            invalidateScrollWork()
            pin.unregisterCallbacks()
            #if DEBUG
            if ScrollTrace.enabled { ScrollTrace.shared.stop(owner: ObjectIdentifier(pin)) }
            #endif
            pinRising = false
            scratch.startMendTask?.cancel()
            scratch.startMendTask = nil
            scratch.missingRowTask?.cancel()
            scratch.missingRowTask = nil
        })
        .onDisappear {
            ChatTrace.shared.note(shownKey, "close")
            #if DEBUG
            ShellTrace.shared.note("chat disappeared \(style == .assistant ? "assistant" : "agents")")
            #endif
        }
        // Kept shell pages do not disappear. Only the visible chat owns its
        // transcript stream; the Agent keeps working on the hub while hidden.
        // Returning subscribes from the retained store's covered sequence.
        .stackSegment()
        .onTabVisibility(appear: {
            model.subscribe(key, by: owner)
            if viewing != nil { model.subscribe(shownKey, by: owner) }
            if !backgroundActivity {
                model.show(key, by: owner)
                model.sawChat(key)
            }
            #if os(iOS)
            updateQuestionReads(shown: true)
            if !backgroundActivity {
                fullPage.document = { fullPageDocument() }
                fullPage.setShown(true)
            }
            #endif
        }, disappear: {
            if !backgroundActivity { rememberReadPosition() }
            #if os(iOS)
            updateQuestionReads(shown: false)
            earlierHistoryRequest = 0
            directionLinkRequest = nil
            store.hideEarlierHistory()
            #endif
            if viewing != nil { model.unsubscribe(shownKey, by: owner) }
            model.unsubscribe(key, by: owner)
            if !backgroundActivity { model.hide(by: owner) }
            #if os(iOS)
            fullPage.setShown(false)
            fullPage.document = nil // it holds this view, whose state holds the page
            #endif
        })
        #if DEBUG && os(iOS)
        // `-fullPagePDF <path>`: once the chat has loaded, writes its Full Page PDF there and the report beside it
        // (<path>.json); `-fullPageMaxHeight <pt>` lowers the height limit (#1609).
        .task(id: "full-page-debug") {
            guard let path = UserDefaults.standard.string(forKey: "fullPagePDF"), !path.isEmpty else { return }
            for _ in 0..<120 where !store.loadedOnce { try? await Task.sleep(for: .milliseconds(250)) }
            try? await Task.sleep(for: .seconds(3))
            var limits = fullPage.limits
            let max = UserDefaults.standard.double(forKey: "fullPageMaxHeight")
            if max > 0 { limits.maxHeight = max }
            if case .success(let pdf) = await fullPage.export(limits: limits) {
                try? pdf.data.write(to: URL(fileURLWithPath: path))
            }
            if let report = fullPage.lastReport, let data = try? JSONEncoder().encode(report) {
                try? data.write(to: URL(fileURLWithPath: path + ".json"))
            }
        }
        #endif
        .onChange(of: session?.needsSeen()) { _, unseen in
            if !backgroundActivity, unseen == true && model.visibleSession == key { model.sawChat(key) }
        }
        .stackSegment()
    }


    // Out of the modifier chain: inline, Swift 6.3 timed out type-checking the Release build.
    var prewarmKey: ChatScratch.WarmKey { .init(store) }

    func prewarmRows() async {
        let chat = store
        let pass = ChatScratch.WarmKey(chat)
        let items = scratch.itemsToPrewarm(in: chat)
        guard !items.isEmpty else { return }
        let scope = RowMemo.scope(pass.session)
        let warm = Task.detached(priority: .utility) { RowMemo.prewarm(items, scope: scope) }
        await withTaskCancellationHandler {
            await warm.value
        } onCancel: {
            warm.cancel()
        }
        guard !Task.isCancelled else { return }
        scratch.finishPrewarm(pass, in: chat)
        askAhead(items, scope: scope)
    }

    /// Asks about the files of messages just read in, before their rows are drawn: a row drawn with the answer never changes
    /// its height for it (#40074). Once the first screen is up and its own rows have asked, so that opening the chat does not
    /// wait for it; not part of the pass, which the next message in cancels.
    func askAhead(_ items: [Item], scope: String) {
        guard let session else { return }
        let files = FileScope(machine: key.machineRef, cwd: session.cwd ?? ""), group = key.group
        Task { [scratch, model, key] in
            let asked = await Task.detached(priority: .utility) { RowMemo.asked(items, scope: scope, limit: FilePresence.aheadMost) }.value
            try? await Task.sleep(for: .seconds(1))
            guard scratch.presentationActive, RowMemo.scope(key) == scope else { return }
            model.filePresence.askAhead(asked, in: files, api: model.api(group))
        }
    }

    /// What covers this page full screen goes (the bar back to its voice chat was tapped, #9887): the picture viewer and
    /// the terminal. Their dismissal shows the page again, which takes the bar away (`VoiceCalls.returned`).
    func closeCovers() {
        if viewingImages != nil { viewingImages = nil }
        if showTerminal {
            showTerminal = false
            resumeOnOpen = false // as its own dismissal does
        }
        if cardTerminal.shown != nil { cardTerminal.close() }
    }

}

/// The chat's actions handed down through the environment (open a file, a link, an image, a subagent…), as closures
/// made once per page that call whatever the page's last render set. A closure written in `body` is a new value on
/// every render and SwiftUI cannot tell it is the same one: every row that reads one (each visible work step reads
/// several) was evaluated again on every push from the hub (2026-10-31, `LiveUpdateTests`).
@MainActor final class ChatActions {
    struct Handlers {
        var openFile: (String) -> Void = { _ in }
        /// A path linked in a message (`PathLinkURL`), at its line.
        var openFileAt: (String, Int?) -> Void = { _, _ in }
        var openLink: (URL) -> Void = { _ in }
        var openPort: (PortLink) -> Void = { _ in }
        var viewImages: (ImageViewing) -> Void = { _ in }
        var attachImage: (UIImage) -> Void = { _ in }
        var loadImage: (String) async -> ImagePayload? = { _ in nil }
        var loadFullText: (String) async throws -> String = { _ in "" }
        var openSubagent: (String) -> Void = { _ in }
        var openWorkflowAgent: (WorkflowAgent) -> Void = { _ in }
        var openPlan: (ChatPlan) -> Void = { _ in }
        var openFold: (Item) async throws -> Void = { _ in }
        var jumpToCall: (String) -> Void = { _ in }
        var jumpToCardLine: (String) -> Void = { _ in }
        var openQuote: (ContextRef) -> Bool = { _ in false }
        /// An app link to one of Persona's pages (`persona://open<path>`, an older `persona://` form, #9926): true when it
        /// opened.
        var openAppLink: (URL) -> Bool = { _ in false }
        var openTurnBranchReview: () -> Void = {}
        var openTurnChangedFile: (TurnChangedFile) -> Void = { _ in }
    }

    private var handlers = Handlers()

    func set(_ h: Handlers) { handlers = h }

    /// A changed file queued to open in `FileViewer` after `ReviewPage` dismisses (avoids simultaneous sheet drop).
    var pendingReviewFallback: (sessionKey: SessionKey, ref: FileRef)?
    private(set) lazy var openFile = FileOpener { [weak self] in self?.handlers.openFile($0) }
    private(set) lazy var openTurnReview = TurnReviewOpener(
        openBranchReview: { [weak self] in self?.handlers.openTurnBranchReview() },
        openChangedFile: { [weak self] in self?.handlers.openTurnChangedFile($0) }
    )
    private(set) lazy var openLink: (URL) -> Void = { [weak self] in self?.handlers.openLink($0) }
    private(set) lazy var openPort: (PortLink) -> Void = { [weak self] in self?.handlers.openPort($0) }
    private(set) lazy var viewImages: (ImageViewing) -> Void = { [weak self] in self?.handlers.viewImages($0) }
    private(set) lazy var attachImage: (UIImage) -> Void = { [weak self] in self?.handlers.attachImage($0) }
    // The async ones run on the main actor, where the handlers are.
    private(set) lazy var loadImage = ImageLoader { @MainActor [weak self] path in
        guard let load = self?.handlers.loadImage else { return nil }
        return await load(path)
    }
    private(set) lazy var loadFullText: (String) async throws -> String = { @MainActor [weak self] id in
        guard let load = self?.handlers.loadFullText else { throw CancellationError() }
        return try await load(id)
    }
    private(set) lazy var openSubagent: (String) -> Void = { [weak self] in self?.handlers.openSubagent($0) }
    private(set) lazy var openWorkflowAgent: (WorkflowAgent) -> Void = { [weak self] in self?.handlers.openWorkflowAgent($0) }
    private(set) lazy var openPlan: (ChatPlan) -> Void = { [weak self] in self?.handlers.openPlan($0) }
    private(set) lazy var openFold: (Item) async throws -> Void = { @MainActor [weak self] item in
        guard let open = self?.handlers.openFold else { return }
        try await open(item)
    }
    private(set) lazy var jumpToCall: (String) -> Void = { [weak self] in self?.handlers.jumpToCall($0) }
    private(set) lazy var jumpToCardLine = CardReplyJumper { [weak self] in self?.handlers.jumpToCardLine($0) }
    private(set) lazy var openQuote: (ContextRef) -> Bool = { [weak self] in self?.handlers.openQuote($0) ?? false }
    /// Web links open in the in-app sheet (Feishu docs in the native reader); anything else as before.
    private(set) lazy var openURL = OpenURLAction { [weak self] url in
        #if os(iOS)
        if let code = CodeCopyURL.parse(url) { // inline code in a reply: copied (#2984)
            CodeCopy.copy(code, said: String(localized: "Copied [Mac Hover 07d6bb]"))
            return .handled
        }
        #endif
        if let ref = PathLinkURL.parse(url) { // a path in a message: the file viewer, at its line
            self?.handlers.openFileAt(ref.path, ref.line)
            return .handled
        }
        if let file = PathLinkURL.local(url) { // an explicit Markdown link to a machine file, absolute or cwd-relative
            self?.handlers.openFileAt(file.path, file.line)
            return .handled
        }
        guard ["http", "https"].contains(url.scheme?.lowercased() ?? ""), let self else {
            // A link to one of Persona's pages written into a message (#9926): handed to the system it came back to
            // `onOpenURL` and went nowhere.
            if self?.handlers.openAppLink(url) == true { return .handled }
            return .systemAction
        }
        handlers.openLink(url)
        return .handled
    }
}



/// Where a work line's or tool run's header is, told to the chat's pin (`workHeadMoved`). Not from Full Page's copies of
/// the lines (#1609): they are off screen, and their positions moved the list the next time a header was tapped.
struct WorkHeadReport: ViewModifier {
    let id: String
    let moved: (String, ChatPin.Spot) -> Void
    @Environment(\.fullPageExport) private var exporting

    func body(content: Content) -> some View {
        if exporting {
            content
        } else {
            content.onGeometryChange(for: ChatPin.Spot.self, of: ChatView.headSpot) { moved(id, $0) }
                #if DEBUG && os(iOS)
                .background { if UnfoldTrace.enabled { DrawnProbe(key: id) } }
                #endif
        }
    }
}


/// The chat list's offset and visible height, watched together (see `scrolled`).
/// Where the list is on the page (`ChatView.chatScroll`): the part over the footer, as the follow, the landings and the
/// navigator take it, and where the list itself ends, which is what moves its rows (`ChatPin.resized`).
nonisolated struct ListFrame: Equatable, Sendable {
    var shown: CGRect
    var edge: CGFloat
}

struct ListScroll: Equatable {
    var offset: CGFloat
    var height: CGFloat
    var x: CGFloat
    /// The content inset at the newest end (the offset there is minus this).
    var top: CGFloat = 0
    var content: CGFloat = 0
    /// What the page shows of the list, over the footer: `height` with the content insets at both ends, which
    /// `containerSize` leaves out. Content no longer than this fits on one screen.
    var shown: CGFloat = 0
    /// The farthest offset the content lets the list rest at, toward the oldest end.
    var farthest: CGFloat = 0
}


struct ChatRegion<Content: View>: View {
    let name: StaticString
    @ViewBuilder var content: () -> Content

    var body: some View {
        #if PERF_SIGNPOST
        let _ = PerfTrace.event(name)
        #endif
        #if DEBUG
        let _ = PerfCount.body("\(name)")
        #endif
        content()
    }
}

struct ChatLiveText: View {
    let store: ChatStore
    /// While the chat holds back what arrives (`Frozen`): the words as they were drawn then. One view either way: drawn
    /// in a branch of its own beside this one (both rows `live`), the frozen words never showed, this view stayed in
    /// the lazy list and went on growing under the finger (2026-11-04, StreamingScrollTests: 9 to 30 pt every delta).
    var held: String?
    var hidesBotmuxSentinel = false
    /// The new conversation layout: the answer streams in the box it settles in (#1666).
    @Environment(\.chatLayout) private var layout
    #if DEBUG
    @Environment(\.streamScrollFixture) private var streamScrollFixture
    #endif

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ChatLiveText")
        #endif
        // Held: the store is not read, so the deltas do not draw this again.
        let text = held ?? store.liveText
        // Held, or the stream over: the words whole, not revealed further (#6651).
        let done = held != nil || store.liveDone
        if !text.isEmpty, !hidesBotmuxSentinel || !BotmuxDisplay.hidesSentinel(text, role: "assistant", mode: .decoded) {
            if layout.on && !layout.reading {
                StreamingText(text: text, done: done)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .chatBoxed(Theme.ChatBox.persona)
                    .chatMark("chat.live")
                    .flippedBack()
                    #if DEBUG
                    .background { liveProbe }
                    #endif
            } else {
                StreamingText(text: text, done: done).chatMark("chat.live").flippedBack()
                    #if DEBUG
                    .background { liveProbe }
                    #endif
            }
        }
    }

    #if DEBUG
    @ViewBuilder private var liveProbe: some View {
        if let fixture = streamScrollFixture {
            ScrollTrace.RowProbe(handoff: fixture.handoff, id: ScrollTrace.Handoff.liveID)
        }
    }
    #endif
}

struct ChatStreamFollow: ViewModifier {
    let store: ChatStore
    let enabled: Bool
    let follow: () -> Void

    func body(content: Content) -> some View {
        let signal = enabled ? Signal(sizeBand: store.liveText.count / 40, populated: store.hasLiveText, finishing: store.liveDone) : nil
        return content.onChange(of: signal) { _, _ in if enabled { follow() } }
    }

    private struct Signal: Equatable {
        let sizeBand: Int
        let populated: Bool
        let finishing: Bool
    }
}


/// A page's dismiss action for code that runs later (a back button's handler). SwiftUI hands out a new `DismissAction`
/// whenever the presentation around the view changes; a big view that declares `@Environment(\.dismiss)` is drawn again
/// each time. `DismissReader` declares it instead and keeps the latest here, unobserved (docs/apple/performance.md P5).
@MainActor final class DismissHolder {
    var action: DismissAction?
}

/// The page owns its row actions until unmount, including while a pushed detail still uses them.
struct DismissReader: UIViewRepresentable {
    let holder: DismissHolder
    let release: () -> Void
    @Environment(\.dismiss) private var dismiss

    func makeCoordinator() -> () -> Void { release }

    func makeUIView(context: Context) -> UIView {
        let view = UIView()
        view.isUserInteractionEnabled = false
        return view
    }

    func updateUIView(_ view: UIView, context: Context) { holder.action = dismiss }
    static func dismantleUIView(_ view: UIView, coordinator: () -> Void) { coordinator() }
}

/// Isolated background driver that syncs `session?.checklist` into `ChatStore.latestPlan` only for older-node
/// `.session` plan sources, so `ChatView.body` never re-maps checklist items during streaming/scroll redraws (#48751).
struct ChatSessionPlanDriver: View {
    let model: AppModel
    let key: SessionKey
    let store: ChatStore

    private struct SyncKey: Equatable {
        var storeID: ObjectIdentifier
        var checklist: SessionChecklist?
    }

    var body: some View {
        if case .session = store.latestPlanSource {
            let checklist = model.session(key)?.checklist
            Color.clear
                .frame(width: Theme.Space.flush, height: Theme.Space.flush)
                .onChange(of: SyncKey(storeID: ObjectIdentifier(store), checklist: checklist), initial: true) { _, next in
                    store.syncSessionChecklist(next.checklist)
                }
        }
    }
}

/// Isolated background driver that observes `ChatStore.workflowFoldIndex` and fetches folded workflow calls without
/// making `ChatView.body` scan `store.items` or subscribe to workflow fold updates (P4/P5, #48751).
struct ChatWorkflowFoldsDriver: View {
    let store: ChatStore
    let key: SessionKey
    let runs: [WorkflowRun]
    let model: AppModel

    var body: some View {
        let folds = store.workflowFoldIndex.foldsHoldingCalls(runs: runs)
        Color.clear
            .task(id: folds.map(\.id)) {
                await WorkflowCallCard.fetchFolds(folds) { [model, key] f in
                    try? await model.unfold(key, f)
                    // Came: it gave its place to its work. Still there: it failed, or there was no hub to ask.
                    return !model.chat(key).items.contains { $0.id == f.id }
                }
            }
    }
}

/// Isolated background driver that tracks the replacement Codex live thread via `AppModel.codexThread(replacing:paneID:)`
/// so `ChatView.body` never reads `model.sessionsByMachine` directly (P5, #48751).
struct ChatCodexFollowDriver: View {
    let key: SessionKey
    let awaitingPane: String?
    let model: AppModel
    let onFollow: (SessionKey) -> Void

    /// The pane of a Codex opened with no first message (`Session.awaitingFirstMessage`): once its first message goes in,
    /// from here or its terminal, its row goes and the thread's comes in that pane, and the page follows it there.
    @State private var codexWaitingPane: String?
    /// The waiting row the pane was noted for: the page follows only while it still shows that row.
    @State private var codexWaitingID: String?

    private var codexThread: SessionKey? {
        guard let pane = codexWaitingPane, codexWaitingID == key.sessionID else { return nil }
        return model.codexThread(replacing: key, paneID: pane)
    }

    var body: some View {
        Color.clear
            .onChange(of: awaitingPane, initial: true) { _, pane in
                if let pane { codexWaitingPane = pane; codexWaitingID = key.sessionID }
            }
            .onChange(of: codexThread) { _, next in
                guard let next else { return }
                codexWaitingPane = nil
                onFollow(next)
            }
    }
}


