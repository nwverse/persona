import SwiftUI

// The question outline on iPhone and iPad (#45454), drawn only while Settings › Labs › Question outline is on
// (`AppModel.directionOutlineEnabled`, shared with the web through `ui_labs.direction_outline`). Off, the chat view sets no
// `questionOutlineChat`, so no bar, mark, menu row or read of the outline exists; Overview draws no section.
//
// - A slim bar floats under the header of the main conversation and of each direction's: a status dot, "Question
//   Outline", the unread count and the newest blocked or active row. It steps aside while the composer is typing.
// - Tapping it opens the outline: a sheet from half height on iPhone, a large sheet on iPad. Filters, folding groups,
//   ✓ to mark read, a swipe right for read ⇄ unread, a swipe left to clear (Undo for five seconds) and More.
// - A message's long-press menu offers "Add to Question Outline"; a message already in it carries a small mark.

/// The conversation an outline bar belongs to: the main one ("" direction) or a direction's own.
struct QuestionOutlineChatContext: Equatable {
    var conversation: String
    var direction: String

    var scope: OutlineScope { OutlineScope(direction: direction) }

    /// Hands a message of this chat to the bar above it, which opens the add form with its first sentence as the title.
    @MainActor func add(anchor: String, text: String) {
        guard !anchor.isEmpty, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        QuestionOutlineMarks.shared.request = .init(conversation: conversation, anchor: anchor, kind: .add(text: text))
    }

    /// The conversations that show an outline, each with its outline's direction: the main one ("") and the directions'.
    static func directions(_ config: APIClient.AssistantState?) -> [String: String] {
        guard let config else { return [:] }
        var out: [String: String] = [:]
        for leader in config.leaders ?? [] where !leader.isEmpty { out[leader] = leader }
        if let main = config.main, !main.isEmpty { out[main] = "" }
        return out
    }
}

extension EnvironmentValues {
    /// Set by the chat view on the main and direction conversations while the Labs switch is on; nil draws nothing.
    @Entry var questionOutlineChat: QuestionOutlineChatContext?
}

// MARK: - Status

extension OutlineStatus {
    var label: String {
        switch self {
        case .inProgress: String(localized: "In progress [Question Outline]")
        case .blocked: String(localized: "Blocked [Question Outline]")
        case .concluded: String(localized: "Concluded [Question Outline]")
        case .interrupted: String(localized: "Interrupted [Question Outline]")
        }
    }

    /// The dot's color: in progress blue, blocked orange, concluded gray; interrupted is hollow (`QuestionOutlineDot`).
    var tint: Color {
        switch self {
        case .inProgress: Palette.systemBlue
        case .blocked: StatusPalette.working.dot
        case .concluded, .interrupted: StatusPalette.idle.dot
        }
    }
}

extension OutlineView {
    var title: String {
        switch self {
        case .unread: String(localized: "Unread [Question Outline]")
        case .activeBlocked: String(localized: "Blocked or active [Question Outline]")
        case .all: String(localized: "All [Question Outline]")
        case .read: String(localized: "Read [Question Outline]")
        case .cleared: String(localized: "Cleared [Question Outline]")
        }
    }
}

/// A 6 pt status dot; always next to the status in words, so color is never the only sign.
struct QuestionOutlineDot: View {
    var status: OutlineStatus

    var body: some View {
        Group {
            if status == .interrupted {
                Circle().strokeBorder(status.tint, lineWidth: Theme.Size.hairline * 2)
            } else {
                Circle().fill(status.tint)
            }
        }
        .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
        .accessibilityHidden(true)
    }
}

// MARK: - Navigation

enum QuestionOutlineNavigation {
    /// The conversation a row leads to: where it was settled, else its direction's, else the main one.
    @MainActor
    static func key(for node: OutlineNode, app: AppModel) -> SessionKey? {
        guard let config = app.assistantConfig else { return nil }
        let group = app.hub?.group ?? ""
        let id = [node.sourceConversationID, node.directionID, config.main ?? ""].first { !$0.isEmpty } ?? ""
        guard !id.isEmpty else { return nil }
        if id == config.main, let main = config.mainKey(group: group) { return main }
        if let known = config.conversations.first(where: { $0.key.sessionID == id }) { return app.inHub(known.key) }
        return SessionKey(group: group, machineID: config.machineID, sessionID: id)
    }

    /// Opens the row's conversation at its message.
    @MainActor
    static func open(_ node: OutlineNode, app: AppModel = .shared) {
        guard let key = key(for: node, app: app) else { return }
        app.openLinked(key, item: node.sourceMessageAnchor.isEmpty ? nil : node.sourceMessageAnchor)
    }
}

// MARK: - The bar above a chat

/// The slim, floating bar under a chat's header (34 pt): it reads the outline once the chat shows and again after any
/// change, and opens the sheet.
struct QuestionOutlineChatBar: View {
    var context: QuestionOutlineChatContext
    /// The composer is typing: the bar steps aside so it never sits between the reader and the keyboard.
    var typing: Bool

    @Environment(\.horizontalSizeClass) private var sizeClass
    @State private var outline = QuestionOutlineModel()
    @State private var presented = false
    @State private var focus: String?
    @State private var adding: QuestionOutlineAddDraft?
    private var marks: QuestionOutlineMarks { .shared }

    var body: some View {
        Button {
            focus = nil
            presented = true
        } label: { label }
            .buttonStyle(.plain)
            .padding(.horizontal, Theme.Space.page)
            .padding(.top, Theme.Space.xs)
            .opacity(typing ? 0 : 1)
            .allowsHitTesting(!typing)
            .animation(Theme.Motion.state, value: typing)
            .accessibilityHidden(typing)
            .accessibilityIdentifier("chat.questionOutline.bar")
            .task(id: "\(context.conversation)|\(marks.revision)") {
                outline.bind(context.scope)
                await outline.follow(marks.revision, includingList: presented)
            }
            .onChange(of: marks.request, initial: true) { _, request in take(request) }
            .sheet(isPresented: $presented) {
                QuestionOutlineSheet(outline: outline, focus: focus, onOpen: { node in
                    presented = false
                    QuestionOutlineNavigation.open(node)
                })
                .questionOutlineSheetSizing(compact: sizeClass != .regular)
            }
            .sheet(item: $adding) { draft in
                QuestionOutlineAddSheet(outline: outline, draft: draft)
                    .presentationDetents([.medium, .large])
            }
    }

    private var label: some View {
        HStack(spacing: Theme.Space.s) {
            QuestionOutlineDot(status: outline.headline?.status ?? .concluded)
            Text(String(localized: "Question Outline [Question Outline]"))
                .font(Theme.Font.captionStrong)
                .foregroundStyle(Color.primary)
                .lineLimit(1)
                .layoutPriority(1)
            if outline.unread > 0 {
                CountBadge(count: outline.unread, look: .accent,
                           label: String(localized: "\(outline.unread) unread [Question Outline]"))
            }
            if let headline = outline.headline {
                Text(headline.title)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .accessibilityLabel(String(localized: "\(headline.status.label): \(headline.title) [Question Outline]"))
            } else if outline.summary != nil, outline.isEmpty {
                Text(String(localized: "Nothing yet [Question Outline]"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.tertiary)
                    .lineLimit(1)
            }
            Spacer(minLength: Theme.Space.flush)
            ThemedIcon(Theme.Icon.expand)
                .font(Theme.Font.label)
                .foregroundStyle(.tertiary)
        }
        .padding(.horizontal, Theme.Space.m)
        .scaledFrame(minHeight: Theme.Size.wellM)
        .surface(in: Capsule())
        .contentShape(Capsule())
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isButton)
        .accessibilityHint(String(localized: "Opens the question outline [Question Outline]"))
    }

    /// A message of this chat asked to be opened in the outline, or added to it.
    private func take(_ request: QuestionOutlineMarks.Request?) {
        guard let request, request.conversation == context.conversation else { return }
        marks.request = nil
        switch request.kind {
        case .open:
            focus = request.anchor
            presented = true
        case .add(let text):
            adding = QuestionOutlineAddDraft(direction: context.direction, conversation: context.conversation,
                                             anchor: request.anchor, title: OutlineRules.draftTitle(text))
        }
    }
}

extension View {
    /// iPhone: from half height, up to full. iPad: a large sheet over the split view, which stays as it is.
    @ViewBuilder func questionOutlineSheetSizing(compact: Bool) -> some View {
        if compact {
            presentationDetents([.medium, .large]).presentationDragIndicator(.visible)
        } else {
            presentationDetents([.large]).presentationSizing(.page)
        }
    }
}

// MARK: - The message's mark

/// "In Question Outline" beside a message that is in its direction's outline: tapping it opens the outline at the row.
struct QuestionOutlineMessageMark: View {
    @Environment(\.questionOutlineChat) private var chat
    @Environment(\.layoutDirection) private var direction
    var anchor: String

    var body: some View {
        if let chat, QuestionOutlineMarks.shared.contains(anchor, direction: chat.direction) {
            Button {
                QuestionOutlineMarks.shared.request = .init(conversation: chat.conversation, anchor: anchor, kind: .open)
            } label: {
                // As small as the starred mark in the other gutter; the finger gets more room than the eye.
                ThemedIcon(Theme.Icon.outline)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.accent)
                    .scaledFrame(width: Theme.Space.l, height: Theme.Space.l)
                    .contentShape(Rectangle().inset(by: -Theme.Space.m))
            }
            .buttonStyle(.plain)
            .offset(x: direction == .rightToLeft ? Theme.Space.l : -Theme.Space.l)
            .accessibilityLabel(String(localized: "In the question outline [Question Outline]"))
            .accessibilityHint(String(localized: "Opens the question outline [Question Outline]"))
            .accessibilityIdentifier("chat-question-outline-mark")
        }
    }
}

// MARK: - The sheet

struct QuestionOutlineSheet: View {
    @Bindable var outline: QuestionOutlineModel
    /// The message anchor whose row the sheet opens at (a message's mark).
    var focus: String?
    var onOpen: (OutlineNode) -> Void

    @Environment(\.dismiss) private var dismiss
    @State private var renaming: OutlineNode?
    @State private var newTitle = ""
    @State private var moving: OutlineNode?
    @State private var merging: OutlineNode?
    @State private var adding: QuestionOutlineAddDraft?
    @State private var editingRules = false
    @State private var confirmClearRead = false

    private var answer: OutlineAnswer? { outline.list ?? outline.summary }

    var body: some View {
        NavigationStack {
            ScrollViewReader { proxy in
                List {
                    Section { filters }
                        .listRowInsets(EdgeInsets())
                        .listRowBackground(Color.clear)
                    content
                }
                .listStyle(.insetGrouped)
                .themedPage()
                .onChange(of: answer, initial: true) { _, _ in scrollToFocus(proxy) }
            }
            .navigationTitle(String(localized: "Question Outline [Question Outline]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { toolbar }
            .overlay(alignment: .bottom) { undoBar }
        }
        .dynamicTypeSize(...Theme.interfaceLargestTypeSize)
        .task { await outline.refresh(includingList: true) }
        .refreshable { await outline.refresh(includingList: true) }
        .alert(String(localized: "Rename [Question Outline]"), isPresented: Binding(get: { renaming != nil }, set: { if !$0 { renaming = nil } })) {
            TextField(String(localized: "Title [Question Outline]"), text: $newTitle)
            Button(String(localized: "Cancel"), role: .cancel) { renaming = nil }
            Button(String(localized: "Save")) {
                if let node = renaming { Task { await outline.rename(node, to: newTitle) } }
                renaming = nil
            }
        }
        .confirmationDialog(String(localized: "Move to [Question Outline]"), isPresented: Binding(get: { moving != nil }, set: { if !$0 { moving = nil } }),
                            titleVisibility: .visible, presenting: moving) { node in
            Button(String(localized: "Top level [Question Outline]")) { Task { await outline.move(node, under: nil) } }
            ForEach(outline.groups(direction: node.directionID, excluding: node.kind.isLeaf ? nil : node.id)) { group in
                if group.id != node.parentID {
                    Button(group.title) { Task { await outline.move(node, under: group.id) } }
                }
            }
        }
        .confirmationDialog(String(localized: "Merge into [Question Outline]"), isPresented: Binding(get: { merging != nil }, set: { if !$0 { merging = nil } }),
                            titleVisibility: .visible, presenting: merging) { group in
            ForEach(outline.mergeTargets(for: group)) { target in
                Button(target.title) { Task { await outline.merge(group, into: target) } }
            }
        } message: { group in
            Text(String(localized: "Everything in “\(group.title)” moves to the group you pick, and “\(group.title)” is cleared. [Question Outline]"))
        }
        .confirmationDialog(String(localized: "Clear read items? [Question Outline]"), isPresented: $confirmClearRead, titleVisibility: .visible) {
            Button(String(localized: "Clear Read Items [Question Outline]"), role: .destructive) { Task { await outline.clearRead() } }
        } message: {
            Text(String(localized: "They move to Cleared, where you can restore them. [Question Outline]"))
        }
        .sheet(item: $adding) { draft in
            QuestionOutlineAddSheet(outline: outline, draft: draft).presentationDetents([.medium, .large])
        }
        .sheet(isPresented: $editingRules) {
            QuestionOutlineRulesSheet(outline: outline)
        }
    }

    @ToolbarContentBuilder private var toolbar: some ToolbarContent {
        ToolbarItem(placement: .cancellationAction) {
            Button(String(localized: "Done")) { dismiss() }
        }
        if outline.offersAll {
            ToolbarItem(placement: .principal) {
                Picker(String(localized: "Show [Question Outline]"), selection: Binding(
                    get: { outline.showsAll }, set: { on in Task { await outline.setShowsAll(on) } })) {
                    Text(String(localized: "This Chat [Question Outline]")).tag(false)
                    Text(String(localized: "All [Question Outline]")).tag(true)
                }
                .pickerStyle(.segmented)
                .fixedSize()
                .accessibilityIdentifier("questionOutline.scope")
            }
        }
        ToolbarItemGroup(placement: .primaryAction) {
            if let direction = outline.scope.direction {
                Button {
                    adding = QuestionOutlineAddDraft(direction: direction, conversation: "", anchor: "", title: "")
                } label: {
                    Label(String(localized: "Add [Question Outline]"), systemImage: Theme.Icon.add)
                }
                .accessibilityIdentifier("questionOutline.add")
            }
            Menu {
                Button(role: .destructive) { confirmClearRead = true } label: {
                    Label(String(localized: "Clear Read Items [Question Outline]"), systemImage: Theme.Icon.archive)
                }
                .disabled(outline.counts.read == 0)
                Button { editingRules = true } label: {
                    Label(String(localized: "Summary Rules… [Question Outline]"), systemImage: Theme.Icon.edit)
                }
            } label: {
                Label(String(localized: "More"), systemImage: Theme.Icon.more)
            }
            .accessibilityIdentifier("questionOutline.more")
        }
    }

    private var filters: some View {
        ScrollView(.horizontal) {
            HStack(spacing: Theme.Space.s) {
                ForEach(OutlineView.allCases) { view in
                    let count = outline.counts.count(view)
                    Button {
                        Task { await outline.choose(view) }
                    } label: {
                        Chip(text: "\(view.title) \(count)", symbol: nil,
                             look: outline.filter == view ? .tint(Theme.accent.opacity(0.16), text: Theme.accent) : .neutral)
                            .scaledFrame(minHeight: Theme.Size.tapTarget)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityAddTraits(outline.filter == view ? .isSelected : [])
                    .accessibilityIdentifier("questionOutline.filter.\(view.rawValue)")
                }
            }
            .padding(.horizontal, Theme.Space.l)
        }
        .scrollIndicators(.hidden)
    }

    @ViewBuilder private var content: some View {
        if let answer, !OutlineRules.leaves(answer).isEmpty || answer.sections.contains(where: { !$0.nodes.isEmpty }) {
            let many = answer.sections.count > 1
            ForEach(answer.sections) { section in
                Section {
                    ForEach(section.nodes) { node in tree(node, depth: 0) }
                } header: {
                    if many { Text(section.label.isEmpty ? String(localized: "Main Chat [Question Outline]") : section.label) }
                }
            }
        } else if outline.loading {
            HStack { Spacer(); ProgressView(); Spacer() }.listRowBackground(Color.clear)
        } else if let failed = outline.failed {
            EmptyStateView(symbol: Theme.Icon.outline, title: String(localized: "Couldn't load the outline [Question Outline]"),
                           message: failed, action: (String(localized: "Try Again"), { Task { await outline.refresh(includingList: true) } }))
                .listRowBackground(Color.clear)
        } else {
            EmptyStateView(symbol: Theme.Icon.outline, title: String(localized: "Nothing here [Question Outline]"),
                           message: String(localized: "Questions settled in your chats appear here. Add one from a message's menu. [Question Outline]"),
                           action: nil)
                .listRowBackground(Color.clear)
        }
    }

    private func tree(_ node: OutlineNode, depth: Int) -> AnyView {
        if node.kind.isLeaf {
            return AnyView(QuestionOutlineRow(node: node, depth: depth, outline: outline, onOpen: onOpen,
                                              onRename: { rename($0) }, onMove: { moving = $0 }).id(node.id))
        }
        let open = Binding(get: { !outline.folded.contains(node.id) },
                           set: { on in if on { outline.folded.remove(node.id) } else { outline.folded.insert(node.id) } })
        return AnyView(DisclosureSection(isExpanded: open) {
            ForEach(node.children) { child in tree(child, depth: depth + 1) }
        } label: {
            HStack(spacing: Theme.Space.s) {
                Text(node.title)
                    .font(Theme.Font.secondaryStrong)
                    .lineLimit(2)
                Spacer(minLength: Theme.Space.flush)
                let count = OutlineRules.leaves(node.children).count
                if count > 0 { Text(count, format: .number).font(Theme.Font.caption).foregroundStyle(.secondary).monospacedDigit() }
            }
            .scaledFrame(minHeight: Theme.Size.tapTarget)
            .contextMenu {
                Button { rename(node) } label: { Label(String(localized: "Rename [Question Outline]"), systemImage: Theme.Icon.edit) }
                Button { moving = node } label: { Label(String(localized: "Move to… [Question Outline]"), systemImage: Theme.Icon.folder) }
                if !outline.mergeTargets(for: node).isEmpty {
                    Button { merging = node } label: { Label(String(localized: "Merge into… [Question Outline]"), systemImage: Theme.Icon.merged) }
                }
            }
        }
        .headerIdentifier("questionOutline.group.\(node.id)"))
    }

    private func rename(_ node: OutlineNode) {
        newTitle = node.title
        renaming = node
    }

    private func scrollToFocus(_ proxy: ScrollViewProxy) {
        guard let focus, let row = OutlineRules.leaves(answer).first(where: { $0.sourceMessageAnchor == focus }) else { return }
        withAnimation(Theme.Motion.standard) { proxy.scrollTo(row.id, anchor: .center) }
    }

    @ViewBuilder private var undoBar: some View {
        if let undo = outline.undo {
            HStack(spacing: Theme.Space.m) {
                Text(String(localized: "Cleared “\(undo.node.title)” [Question Outline]"))
                    .font(Theme.Font.secondary)
                    .lineLimit(1)
                Spacer(minLength: Theme.Space.flush)
                Button(String(localized: "Undo")) { Task { await outline.restore(undo.node) } }
                    .font(Theme.Font.secondaryStrong)
                    .scaledFrame(minHeight: Theme.Size.tapTarget)
                    .accessibilityIdentifier("questionOutline.undo")
            }
            .padding(.horizontal, Theme.Space.l)
            .surface(in: Capsule())
            .padding(.horizontal, Theme.Space.page)
            .padding(.bottom, Theme.Space.l)
            .transition(.move(edge: .bottom).combined(with: .opacity))
            .id(undo.id)
        }
    }
}

/// One item: its dot and status in words, its title and summary, ✓ to mark it read; swipes and More for the rest.
struct QuestionOutlineRow: View {
    var node: OutlineNode
    var depth: Int
    var outline: QuestionOutlineModel
    var onOpen: (OutlineNode) -> Void
    var onRename: (OutlineNode) -> Void
    var onMove: (OutlineNode) -> Void

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            QuestionOutlineDot(status: node.status)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(node.title)
                    .font(node.read || node.cleared ? Theme.Font.secondary : Theme.Font.secondaryStrong)
                    .foregroundStyle(node.read || node.cleared ? AnyShapeStyle(.secondary) : AnyShapeStyle(.primary))
                    .lineLimit(3)
                Text(node.summary.isEmpty ? node.status.label : "\(node.status.label) · \(node.summary)")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            if !node.read, !node.cleared {
                Button {
                    Haptics.tap()
                    Task { await outline.toggleRead(node) }
                } label: {
                    ThemedIcon(Theme.Icon.done)
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.accent)
                        .tapTargetFrame()
                        .contentShape(.rect)
                }
                .buttonStyle(.borderless)
                .accessibilityLabel(String(localized: "Mark as Read [Question Outline]"))
                .accessibilityIdentifier("questionOutline.ack.\(node.id)")
            }
        }
        .scaledFrame(minHeight: Theme.Size.tapTarget)
        .padding(.leading, CGFloat(depth) * Theme.Space.indentUnit)
        .contentShape(.rect)
        .onTapGesture { onOpen(node) }
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isButton)
        .accessibilityAction(named: String(localized: "Open in Chat [Question Outline]")) { onOpen(node) }
        .swipeActions(edge: .leading, allowsFullSwipe: true) {
            if !node.cleared {
                Button {
                    Task { await outline.toggleRead(node) }
                } label: {
                    Label(node.read ? String(localized: "Mark as Unread [Question Outline]") : String(localized: "Mark as Read [Question Outline]"),
                          systemImage: node.read ? Theme.Icon.undo : Theme.Icon.done)
                }
                .tint(Theme.accent)
            }
        }
        .swipeActions(edge: .trailing, allowsFullSwipe: true) {
            if node.cleared {
                Button {
                    Task { await outline.restore(node) }
                } label: { Label(String(localized: "Restore [Question Outline]"), systemImage: Theme.Icon.undo) }
            } else {
                Button(role: .destructive) {
                    Task { await outline.clear(node) }
                } label: { Label(String(localized: "Clear [Question Outline]"), systemImage: Theme.Icon.archive) }
                Button { onMove(node) } label: { Label(String(localized: "Move to… [Question Outline]"), systemImage: Theme.Icon.folder) }
                Button { onRename(node) } label: { Label(String(localized: "Rename [Question Outline]"), systemImage: Theme.Icon.edit) }
            }
        }
        .contextMenu {
            Button { onOpen(node) } label: { Label(String(localized: "Open in Chat [Question Outline]"), systemImage: Theme.Icon.disclosure) }
            Button { onRename(node) } label: { Label(String(localized: "Rename [Question Outline]"), systemImage: Theme.Icon.edit) }
            Button { onMove(node) } label: { Label(String(localized: "Move to… [Question Outline]"), systemImage: Theme.Icon.folder) }
        }
        .accessibilityIdentifier("questionOutline.row.\(node.id)")
    }
}

// MARK: - Add

/// What the add form starts with: a message's anchor and drafted title, or nothing (the sheet's +).
struct QuestionOutlineAddDraft: Identifiable, Equatable {
    var direction: String
    var conversation: String
    var anchor: String
    var title: String
    let id = UUID()
}

struct QuestionOutlineAddSheet: View {
    var outline: QuestionOutlineModel
    var draft: QuestionOutlineAddDraft

    @Environment(\.dismiss) private var dismiss
    @State private var title = ""
    /// The group picked: an existing one's id, `Self.newGroup`, or "" for none.
    @State private var group = ""
    @State private var newGroup = ""
    @State private var saving = false
    private static let newGroup = "\u{0}new"

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField(String(localized: "Title [Question Outline]"), text: $title, axis: .vertical)
                        .lineLimit(1...4)
                        .accessibilityIdentifier("questionOutline.add.title")
                }
                Section(String(localized: "Group [Question Outline]")) {
                    Picker(String(localized: "Group [Question Outline]"), selection: $group) {
                        Text(String(localized: "No group [Question Outline]")).tag("")
                        ForEach(outline.groups(direction: draft.direction)) { g in Text(g.title).tag(g.id) }
                        Text(String(localized: "New Group… [Question Outline]")).tag(Self.newGroup)
                    }
                    .accessibilityIdentifier("questionOutline.add.group")
                    if group == Self.newGroup {
                        TextField(String(localized: "Group name [Question Outline]"), text: $newGroup)
                            .accessibilityIdentifier("questionOutline.add.newGroup")
                    }
                }
            }
            .navigationTitle(String(localized: "Add to Question Outline [Question Outline]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button(String(localized: "Cancel")) { dismiss() } }
                ToolbarItem(placement: .confirmationAction) {
                    if saving { ProgressView() } else {
                        Button(String(localized: "Add [Question Outline]")) { Task { await add() } }
                            .disabled(trimmed.isEmpty || (group == Self.newGroup && newGroup.trimmingCharacters(in: .whitespaces).isEmpty))
                            .accessibilityIdentifier("questionOutline.add.submit")
                    }
                }
            }
        }
        .dynamicTypeSize(...Theme.interfaceLargestTypeSize)
        .onAppear { if title.isEmpty { title = draft.title } }
        .task { if outline.summary == nil { await outline.refresh() } }
    }

    private var trimmed: String { title.trimmingCharacters(in: .whitespacesAndNewlines) }

    private func add() async {
        saving = true
        defer { saving = false }
        var body = OutlineNodeAddBody(directionID: draft.direction, title: trimmed)
        if group == Self.newGroup { body.groupTitle = newGroup.trimmingCharacters(in: .whitespaces) }
        else if !group.isEmpty { body.parentID = group }
        if !draft.anchor.isEmpty {
            body.sourceConversationID = draft.conversation
            body.sourceMessageAnchor = draft.anchor
        }
        if await outline.add(body) {
            Haptics.success()
            dismiss()
        }
    }
}

// MARK: - Summary rules

/// ⋯ › Summary Rules: what the automatic summary is told for this outline (`prompt-config`).
struct QuestionOutlineRulesSheet: View {
    var outline: QuestionOutlineModel

    @Environment(\.dismiss) private var dismiss
    @State private var config: OutlinePromptConfig?
    @State private var instructions = ""
    @State private var requireSubject = true
    @State private var failed: String?
    @State private var saving = false

    var body: some View {
        NavigationStack {
            Form {
                if let failed {
                    Section { Text(failed).foregroundStyle(Theme.danger) }
                }
                Section {
                    TextField(String(localized: "For example: one row per decision, with the owner's name [Question Outline]"),
                              text: $instructions, axis: .vertical)
                        .lineLimit(4...12)
                        .accessibilityIdentifier("questionOutline.rules.text")
                } header: {
                    Text(String(localized: "Your rules [Question Outline]"))
                } footer: {
                    if config?.inherited == true { Text(String(localized: "Uses the default rules until you save your own. [Question Outline]")) }
                }
                Section {
                    Toggle(String(localized: "Only questions with a clear subject [Question Outline]"), isOn: $requireSubject)
                }
                if config != nil, config?.inherited != true {
                    Section {
                        Button(String(localized: "Use Default Rules [Question Outline]"), role: .destructive) { Task { await reset() } }
                    }
                }
            }
            .disabled(config == nil || saving)
            .overlay { if config == nil && failed == nil { ProgressView() } }
            .navigationTitle(String(localized: "Summary Rules [Question Outline]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button(String(localized: "Cancel")) { dismiss() } }
                ToolbarItem(placement: .confirmationAction) {
                    Button(String(localized: "Save")) { Task { await save() } }.disabled(config == nil || saving)
                }
            }
        }
        .dynamicTypeSize(...Theme.interfaceLargestTypeSize)
        .task { await load() }
    }

    private func adopt(_ next: OutlinePromptConfig) {
        config = next
        instructions = next.customInstructions
        requireSubject = next.requireExplicitSubject
        failed = nil
    }

    private func load() async {
        do { adopt(try await outline.loadPrompt()) } catch { failed = error.shown ?? String(localized: "Can't reach the hub") }
    }

    private func save() async {
        saving = true
        defer { saving = false }
        do {
            adopt(try await outline.savePrompt(instructions, requireExplicitSubject: requireSubject))
            dismiss()
        } catch { failed = error.shown ?? String(localized: "Can't reach the hub") }
    }

    private func reset() async {
        saving = true
        defer { saving = false }
        do { adopt(try await outline.resetPrompt()) } catch { failed = error.shown ?? String(localized: "Can't reach the hub") }
    }
}

// MARK: - Overview

/// Overview's summary, after Needs You: the first blocked and unread rows of every direction, and See All.
struct OverviewQuestionOutlineSection: View {
    @Environment(\.horizontalSizeClass) private var sizeClass
    @State private var outline = QuestionOutlineModel()
    @State private var presented = false
    private var marks: QuestionOutlineMarks { .shared }

    var body: some View {
        content
            .task(id: marks.revision) { await outline.follow(marks.revision, includingList: presented) }
            .sheet(isPresented: $presented) {
                QuestionOutlineSheet(outline: outline, focus: nil, onOpen: { node in
                    presented = false
                    QuestionOutlineNavigation.open(node)
                })
                .questionOutlineSheetSizing(compact: sizeClass != .regular)
            }
    }

    @ViewBuilder private var content: some View {
        let items = outline.overviewItems
        if outline.summary != nil {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                HStack {
                    OverviewSectionHeading(title: String(localized: "Question Outline [Question Outline]"),
                                           symbol: Theme.Icon.outline, tint: Theme.accent)
                    Button(String(localized: "See All [Question Outline]")) { presented = true }
                        .font(Theme.Font.secondary)
                        .accessibilityIdentifier("overview.questionOutline.all")
                }
                VStack(alignment: .leading, spacing: Theme.Space.flush) {
                    if items.isEmpty {
                        Text(String(localized: "Nothing blocked or unread. [Question Outline]"))
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .padding(.vertical, Theme.Space.s)
                    }
                    ForEach(items) { node in
                        if node.id != items.first?.id { Divider().padding(.leading, Theme.Space.l) }
                        Button { QuestionOutlineNavigation.open(node) } label: {
                            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                                QuestionOutlineDot(status: node.status)
                                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                    Text(node.title)
                                        .font(Theme.Font.secondaryStrong)
                                        .foregroundStyle(Color.primary)
                                        .lineLimit(2)
                                    Text(node.status.label)
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.secondary)
                                }
                                .frame(maxWidth: .infinity, alignment: .leading)
                                ThemedIcon(Theme.Icon.disclosure)
                                    .font(Theme.Font.label)
                                    .foregroundStyle(.tertiary)
                            }
                            .padding(.vertical, Theme.Space.s)
                            .scaledFrame(minHeight: Theme.Size.tapTarget)
                            .contentShape(.rect)
                        }
                        .buttonStyle(.plain)
                        .accessibilityIdentifier("overview.questionOutline.\(node.id)")
                    }
                }
                .card()
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("overview.section.questionOutline")
        }
    }
}
