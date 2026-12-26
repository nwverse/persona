#if os(iOS)
import SwiftUI

/// ShellState still owns the selected page and targeted routes. This bar is also the drop target: the system
/// tab bar cannot animate a placeholder under a lifted item, or display six places without a second More page.
struct PhoneChatTabs<Pages: View>: View {
    let shell: ShellState
    @ViewBuilder var pages: Pages
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase
    @Environment(\.layoutDirection) private var direction
    @State private var bar = PhoneBarEditor()

    private var showsBar: Bool {
        if shell.moreShown { return true }
        if shell.pinShown != nil { return shell.pinDepth == 0 }
        return shell.atRoot
    }

    var body: some View {
        VStack(spacing: Theme.Space.flush) {
            pages
                .overlay {
                    if let id = shell.pinShown, let card = bar.pins.first(where: { $0.id == id }) {
                        PinnedPlace(card: card).id(card.id)
                    }
                }
            if showsBar && !KeyboardState.shared.isUp {
                PhoneBarStrip(bar: bar, shell: shell)
            }
        }
        .overlay { PhoneBarLift(bar: bar) }
        .coordinateSpace(name: PhoneBarEditor.space)
        .background {
            PhoneBarPress(bar: bar, active: shell.moreShown && shell.moreDepth == 0 && !shell.drawer.isOut && !model.shellSettings && phase == .active)
        }
        .environment(\.phoneBar, bar)
        .onChange(of: direction, initial: true) { bar.rtl = direction == .rightToLeft }
        .onAppear { bar.follow(model) }
        .onChange(of: bar.pins.map(\.id), initial: true) { _, keys in shell.setPins(keys) }
        .onChange(of: bar.editing, initial: true) { _, editing in shell.editingBar = editing }
        .onChange(of: shell.moreShown && shell.moreDepth == 0 && !model.shellSettings) { _, atCards in
            if !atCards { bar.cancel(); bar.query = "" }
        }
        .onChange(of: phase) { _, next in if next != .active { bar.cancel() } }
        .onDisappear { bar.stop(); shell.editingBar = false }
    }
}

private struct PhoneBarStrip: View {
    let bar: PhoneBarEditor
    let shell: ShellState
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        HStack(spacing: Theme.Space.flush) {
            ForEach(bar.tabs) { card in
                let chosen = card.choice == ShellTabChoice(shell) || (card.id == "more" && shell.page == 1 && !bar.hasAgents && !shell.isCoveringTab)
                MoreCard(card: card, action: {
                    if bar.editing { bar.choose(card) }
                    else if case .space(let slug) = card.target {
                        shell.select(0, animated: false)
                        shell.show(slug.map(ShellPage.space) ?? .newSpace)
                    } else { shell.pick(card.choice) }
                }, style: .tab(selected: chosen))
                .frame(minWidth: Theme.Size.tapTarget, maxWidth: Theme.PhoneChats.tabWidth)
                .disabled(bar.editing && (!bar.canMove(card) || bar.lift?.card.id == card.id))
                .opacity(bar.lift?.card.id == card.id ? 0 : 1)
            }
        }
        .animation(reduceMotion ? nil : Theme.Motion.state, value: bar.tabs.map(\.id))
        .frame(maxWidth: .infinity)
        .padding(.horizontal, Theme.Space.s)
        .padding(.bottom, Theme.Space.xs)
        .background(Theme.pageBackground.ignoresSafeArea(edges: .bottom))
        .onGeometryChange(for: CGRect.self, of: { $0.frame(in: .named(PhoneBarEditor.space)).integral }) { rect in
            if bar.strip != rect { bar.strip = rect }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("phone-bar")
    }
}

private struct PhoneBarLift: View {
    let bar: PhoneBarEditor
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        if let lift = bar.lift {
            let docked = bar.slot != nil
            Group {
                if let slot = bar.slot {
                    let width = min(Theme.PhoneChats.tabWidth, bar.strip.width / CGFloat(bar.tabs.count))
                    let dx = CGFloat(slot + 1) - CGFloat(bar.tabs.count - 1) / 2
                    ThemedIcon(lift.card.symbol).font(Theme.Font.title)
                        .frame(width: min(Theme.Size.box72, width), height: Theme.Size.avatarXL)
                        .background(Theme.pageBackground, in: .capsule)
                        .position(x: bar.strip.midX + (bar.rtl ? -dx : dx) * width, y: bar.strip.midY - Theme.Space.xxs)
                } else {
                    PhoneTileFace(card: lift.card, adding: false)
                        .frame(width: lift.size.width, height: lift.size.height)
                        .position(x: bar.point.x, y: bar.point.y - Theme.PhoneChats.liftHeight)
                }
            }
            .shadow(color: Theme.PhoneChats.liftShade, radius: Theme.Space.l, y: Theme.Space.s)
            .animation(reduceMotion ? nil : Theme.Motion.state, value: docked)
            .animation(reduceMotion ? nil : Theme.Motion.state, value: bar.slot)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
        }
    }
}

/// More owns the search and the transaction. Editing dismisses the keyboard and restores the whole grid, so
/// even an empty result set can receive an item dragged up from the bar.
struct PhoneMorePage<History: View, Search: View>: View {
    @Bindable var bar: PhoneBarEditor
    var open: (MorePage.Card.Target) -> Void
    let history: History
    let search: Search
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        VStack(spacing: Theme.Space.s) {
            header
            ScrollView {
                VStack(alignment: .leading, spacing: Theme.Space.l) {
                    grid(bar.main)
                    if !bar.away.isEmpty {
                        Text("shell.more.putAway").font(Theme.Font.sectionHeader).foregroundStyle(.secondary)
                        grid(bar.away)
                    }
                    if bar.main.isEmpty && bar.away.isEmpty && !bar.query.isEmpty {
                        Text("No Results for “\(bar.query)”").font(Theme.Font.body).foregroundStyle(.secondary)
                            .padding(.top, Theme.Space.xl)
                    }
                }
                .padding(.horizontal, Theme.PhoneChats.inset)
                .padding(.vertical, Theme.Space.s)
                .animation(reduceMotion ? nil : Theme.Motion.state, value: bar.editing ? bar.tabs.map(\.id) : [])
            }
            .background { PhoneBarAnchor(bar: bar, id: "", inBar: false) }
            .scrollDismissesKeyboard(.interactively)
            .accessibilityIdentifier("more-page")
            if bar.editing {
                if bar.lift == nil {
                    Text(bar.full ? String(localized: "The bar is full. Tap a shortcut to move or remove it. [Phone Chats]") : String(localized: "Tap a card to add it. Tap a shortcut to move or remove it. [Phone Chats]"))
                        .font(Theme.Font.caption).foregroundStyle(.secondary).multilineTextAlignment(.center)
                        .padding(.horizontal, Theme.PhoneChats.inset).padding(.bottom, Theme.Space.s)
                }
            } else { search }
        }
        .background(Theme.pageBackground)
        .accessibilityAction(.escape) { if bar.editing { bar.cancel() } else { Keyboard.dismiss(); bar.query = "" } }
        .accessibleConfirmationDialog(Text(bar.adjusting?.title ?? ""),
            isPresented: Binding(get: { bar.adjusting != nil }, set: { if !$0 { bar.adjusting = nil } }),
            titleVisibility: .visible, hasCancel: true, presenting: bar.adjusting) { card in
            if let index = bar.tabs.firstIndex(where: { $0.id == card.id }), bar.canMove(card) {
                PageArrangementActions(index: index - 1, count: bar.tabs.count - 2,
                                       canEdit: true, canOmit: true, horizontal: true,
                                       onMove: { bar.step(card, $0 < index - 1 ? -1 : 1) },
                                       onOmit: { bar.place(card, at: nil) })
            }
            Button("Cancel", role: .cancel) { bar.adjusting = nil }
        }
    }

    private var header: some View {
        ZStack {
            Text(bar.editing ? String(localized: "Edit Tab Bar [Phone Chats]") : String(localized: "More"))
                .font(Theme.Font.heading).lineLimit(1).minimumScaleFactor(0.8).accessibilityAddTraits(.isHeader)
                .padding(.horizontal, Theme.Size.box80)
            if bar.editing {
                PhoneBarEditActions(disabled: bar.lift != nil, onCancel: bar.cancel, onConfirm: { bar.confirm(in: model) })
            } else {
                HStack(spacing: Theme.Space.s) {
                    history
                    Spacer(minLength: Theme.Space.s)
                    MoreReorder(inline: true, reorder: bar.edit).buttonStyle(.plain)
                }
            }
        }
        .lineLimit(1)
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, Theme.Space.s)
        .dynamicTypeSize(...Theme.Shell.topBarLargestTypeSize)
    }

    private func grid(_ cards: [MorePage.Card]) -> some View {
        ExtensionColumnsLayout(most: 2, spacing: Theme.Space.l) {
            ForEach(cards) { card in
                MoreCard(card: card, action: {
                    if bar.editing { bar.choose(card) }
                    else { Keyboard.dismiss(); open(card.target) }
                }, style: .tile)
                .disabled(bar.editing && (bar.full || !bar.canMove(card)))
            }
        }
    }
}
#endif
