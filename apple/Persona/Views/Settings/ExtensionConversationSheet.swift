import SwiftUI

/// Wraps an extension page with a native collaboration host mounted through
/// `.environment(\.extensionConversationHost, host)`.
///
/// - Compact / narrow windows: presents a native `.sheet` with `.fraction(0.6)` and `.large` detents.
/// - Wide regular-width windows (iPad / Mac): presents a side-by-side trailing panel without changing
///   the extension page's structural identity, preserving local edits and scroll position on open/close.
struct ExtensionConversationHostContainer<Content: View>: View {
    @Environment(\.extensionConversationHost) private var externalHost
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var host = ExtensionConversationHostController()
    @State private var detent: PresentationDetent = .fraction(0.6)
    var defaultTitle: String
    @ViewBuilder var content: () -> Content

    var body: some View {
        let usesOwnHost = externalHost == nil
        let showsSidePanel = usesOwnHost && host.isPresentingSidePanel
        let panelWidth = ExtensionConversationLayout.resolvedPanelWidth(for: host.containerWidth)

        HStack(spacing: Theme.Space.flush) {
            content()
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .environment(\.extensionConversationHost, externalHost ?? host)

            if showsSidePanel, let visit = host.activeVisit {
                Divider()
                ExtensionConversationSheet(
                    controller: host,
                    visit: visit,
                    mode: .sidePanel,
                    onClose: { host.dismiss() }
                )
                .frame(width: panelWidth)
                .transition(.move(edge: .trailing).combined(with: .opacity))
            }
        }
        .animation(reduceMotion ? nil : Theme.Motion.layout, value: showsSidePanel)
        .onGeometryChange(for: CGFloat.self) { $0.size.width.rounded() } action: { width in
            host.defaultTitle = defaultTitle
            host.updateLayout(horizontalSizeClass: horizontalSizeClass, width: width)
        }
        .onChange(of: horizontalSizeClass, initial: true) { _, next in
            host.defaultTitle = defaultTitle
            host.updateLayout(horizontalSizeClass: next, width: host.containerWidth)
        }
        .onChange(of: defaultTitle, initial: true) { _, next in
            host.defaultTitle = next
        }
        .sheet(
            isPresented: Binding(
                get: { usesOwnHost && host.isPresentingSheet },
                set: { presented in
                    if !presented { host.handleSheetDismiss() }
                }
            ),
            onDismiss: { host.handleSheetDismiss() }
        ) {
            if let visit = host.activeVisit {
                ExtensionConversationSheet(
                    controller: host,
                    visit: visit,
                    mode: .sheet,
                    onClose: { host.dismiss() }
                )
                .presentationDetents([.fraction(0.6), .large], selection: $detent)
                .presentationDragIndicator(.visible)
                .presentationBackgroundInteraction(.enabled(upThrough: .fraction(0.6)))
            }
        }
    }
}

/// Platform-shared native collaboration surface for extension discussions.
/// Reuses `ChatView` independently for verified bound conversations without inheriting
/// `SideSessions` parent-child permission semantics.
struct ExtensionConversationSheet: View {
    @Bindable var controller: ExtensionConversationHostController
    let visit: ExtensionConversation
    let mode: ExtensionConversationLayoutMode
    var onClose: () -> Void
    /// Optional chat container builder for deterministic SwiftUI tests; defaults to native `ChatView`.
    var embeddedChat: ((SessionKey, String) -> AnyView)? = nil

    @Environment(\.shellRailEdge) private var railEdge

    var body: some View {
        let state = controller.displayState
        Group {
            if mode == .sheet {
                NavigationStack {
                    surfaceContent(state)
                        .navigationBarTitleDisplayMode(.inline)
                        .toolbar {
                            SheetClose(id: "ext-collab-close") { onClose() }
                            ToolbarItem(placement: .principal) {
                                headerTitleView(state)
                            }
                            if state.canOpenFull {
                                ToolbarItem(placement: .topBarTrailing) {
                                    Button {
                                        Haptics.tap()
                                        Task { await controller.openFullConversation() }
                                    } label: {
                                        ToolbarIcon(Theme.Icon.enlarge)
                                    }
                                    .accessibilityLabel(String(localized: "Open full conversation [Extension Collaboration]"))
                                    .accessibilityIdentifier("ext-collab-open-full")
                                }
                            }
                        }
                }
            } else {
                VStack(spacing: Theme.Space.flush) {
                    sidePanelHeader(state)
                    Divider()
                    surfaceContent(state)
                }
            }
        }
        .background(Theme.pageBackground)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("ext-collab-container")
    }

    private func headerTitleView(_ state: ExtensionConversationDisplayState) -> some View {
        VStack(spacing: Theme.Space.xxs) {
            Text(state.headerTitle)
                .font(Theme.Font.heading)
                .foregroundStyle(.primary)
                .lineLimit(1)
            if let subtitle = state.subtitle {
                Text(subtitle)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
        }
        .accessibilityElement(children: .combine)
    }

    private func sidePanelHeader(_ state: ExtensionConversationDisplayState) -> some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.conversation)
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(Theme.accent)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(state.headerTitle)
                    .font(Theme.Font.heading)
                    .foregroundStyle(.primary)
                    .lineLimit(1)
                if let subtitle = state.subtitle {
                    Text(subtitle)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }
            Spacer(minLength: Theme.Space.s)
            if state.canOpenFull {
                Button {
                    Haptics.tap()
                    Task { await controller.openFullConversation() }
                } label: {
                    ThemedIcon(Theme.Icon.enlarge)
                        .font(Theme.Font.secondaryStrong)
                        .scaledFrame(width: Theme.Size.well, height: Theme.Size.well)
                }
                .themedButton()
                .clipShape(.circle)
                .accessibilityLabel(String(localized: "Open full conversation [Extension Collaboration]"))
                .accessibilityIdentifier("ext-collab-open-full")
            }
            Button {
                Haptics.tap()
                onClose()
            } label: {
                ThemedIcon(Theme.Icon.close)
                    .font(Theme.Font.secondaryStrong)
                    .scaledFrame(width: Theme.Size.well, height: Theme.Size.well)
            }
            .themedButton()
            .clipShape(.circle)
            .keyboardShortcut(.cancelAction)
            .accessibilityLabel(String(localized: "Close"))
            .accessibilityIdentifier("ext-collab-close")
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder
    private func surfaceContent(_ state: ExtensionConversationDisplayState) -> some View {
        VStack(spacing: Theme.Space.flush) {
            if let verifiedKey = state.verifiedSessionKey, state.showsEmbeddedChat {
                embeddedChatContainer(key: verifiedKey, manager: visit.origin.owner.manager)
            } else if state.verifyingSession {
                VStack(spacing: Theme.Space.m) {
                    ProgressView()
                    Text("Loading… [Personal Agent Session View 4927a5]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                draftPlaceholderBody(state)
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    @ViewBuilder
    private func embeddedChatContainer(key: SessionKey, manager: String) -> some View {
        Group {
            if let embeddedChat {
                embeddedChat(key, manager)
            } else {
                ChatView(key: key, style: .assistant, itemManager: manager)
                    .id(key)
                    .environment(\.shellChat, false)
                    .environment(\.shell, nil)
                    .environment(\.assistantTopExtra, -AssistantTopBar.room(railEdge))
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .accessibilityIdentifier("ext-collab-embedded-chat")
    }

    private func draftPlaceholderBody(_ state: ExtensionConversationDisplayState) -> some View {
        VStack(spacing: Theme.Space.flush) {
            Spacer(minLength: Theme.Space.l)
            draftDock(state)
        }
    }

    private func draftDock(_ state: ExtensionConversationDisplayState) -> some View {
        let draftBinding = Binding(
            get: { visit.isCurrent ? visit.draft : "" },
            set: { controller.setDraft($0) }
        )
        return VStack(alignment: .leading, spacing: Theme.Space.s) {
            Divider()
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if let feedback = state.feedback {
                    Text(feedback.message)
                        .font(Theme.Font.caption)
                        .foregroundStyle(feedback.tone == .error ? Theme.danger : Color.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("ext-collab-feedback")
                }
                TextField(
                    String(localized: "Write your question or notes… [Extension Collaboration]"),
                    text: draftBinding,
                    axis: .vertical
                )
                .font(Theme.Font.body)
                .lineLimit(3...6)
                .textFieldStyle(.plain)
                .accessibilityLabel(String(localized: "Message draft [Extension Collaboration]"))
                .accessibilityIdentifier("ext-collab-draft-input")
                if state.binding.showsSendAction {
                    HStack(spacing: Theme.Space.s) {
                        Text(
                            state.canSendDraft
                                ? String(localized: "Draft stays saved while you remain on this page. [Extension Collaboration]")
                                : String(localized: "Draft saved locally; sending isn't connected yet. [Extension Collaboration]")
                        )
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: Theme.Space.s)
                        Button {
                            Haptics.tap()
                            Task { await controller.sendDraft() }
                        } label: {
                            Text("Send").buttonLabelLine()
                        }
                        .themedButton(prominent: true)
                        .disabled(!state.canSubmitDraft)
                        .accessibilityIdentifier("ext-collab-send")
                    }
                }
            }
            .padding(.horizontal, Theme.Space.page)
            .padding(.vertical, Theme.Space.m)
        }
        .background(Theme.pageBackground)
    }
}
