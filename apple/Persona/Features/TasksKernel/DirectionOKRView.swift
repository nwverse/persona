#if os(iOS)
import Charts
import CryptoKit
import Foundation
import PersonaWire
import SwiftUI
import TasksKernel
import TaskWorkspace

// MARK: - View data

/// A task resolved from the current workspace projection. Unknown IDs stay as inert short-ID placeholders.
struct DirectionOKRTaskInfo: Identifiable, Sendable {
    let id: String
    let title: String
    let status: String?

    init(id: String, title: String, status: String?) {
        self.id = id
        self.title = title
        self.status = status
    }
}

// MARK: - Pure formatting

enum DirectionOKRFormat {
    static func value(_ number: Double?, unit: String?) -> String {
        guard let number, number.isFinite else { return "—" }
        let text = formatNumber(number)
        let cleanUnit = unit?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard !cleanUnit.isEmpty else { return text }
        return cleanUnit == "%" ? "\(text)%" : "\(text) \(cleanUnit)"
    }

    static func statusLabel(_ status: DirectionOKRKRStatus) -> String? {
        switch status {
        case .met: return String(localized: "Met [Direction OKR]")
        case .partial: return String(localized: "Partial [Direction OKR]")
        case .notMet: return String(localized: "Not met [Direction OKR]")
        case .paused: return String(localized: "Paused [Direction OKR]")
        case .unknown: return nil
        }
    }

    static func statusLook(_ status: DirectionOKRKRStatus) -> Chip.Look {
        switch status {
        case .met: return .tint(Theme.positive)
        case .partial: return .tint(Theme.softTint(Theme.caution), text: Theme.cautionText)
        case .notMet: return .tint(Theme.danger)
        case .paused, .unknown: return .neutral
        }
    }

    private static func formatNumber(_ value: Double) -> String {
        let absValue = abs(value)
        let isWhole = value.rounded(.towardZero) == value
        let maxFraction = absValue >= 100 || isWhole ? 0 : (absValue >= 10 ? 1 : 2)
        let normalized = absValue < 0.5 * pow(10, -Double(maxFraction)) ? 0.0 : value
        return normalized.formatted(.number.precision(.fractionLength(0...maxFraction)))
    }
}

// MARK: - DirectionPage section

struct DirectionOKRPageSection: View {
    let store: DirectionOKRStore
    var taskInfo: [String: DirectionOKRTaskInfo] = [:]
    var onOpenTask: ((String) -> Void)?

    var body: some View {
        if store.isUnavailable {
            EmptyView()
        } else if let snapshot = store.snapshot, DirectionOKRContent.isVisible(snapshot) {
            Section {
                DirectionOKRContent(
                    snapshot: snapshot,
                    store: store,
                    taskInfo: taskInfo,
                    onOpenTask: onOpenTask
                )
                .themedRow()
                .accessibilityElement(children: .contain)
                .accessibilityIdentifier("direction-okr-section")
            }
        } else if store.snapshot == nil, let error = store.loadError {
            Section {
                retryBar(error: error)
                    .themedRow()
            } header: {
                Text(String(localized: "Direction objective [Direction OKR]"))
            }
        }
    }

    private func retryBar(error: any Error) -> some View {
        NoticeBanner(
            text: TasksKernelFormat.errorMessage(error),
            tone: .caution,
            symbol: Theme.Icon.error
        ) {
            Button(String(localized: "Retry [Direction OKR]")) {
                Haptics.tap()
                Task { await store.retry() }
            }
            .accessibilityIdentifier("direction-okr-retry")
        }
    }
}

/// Finds the direction page's scope and loads its lightweight OKR snapshot.
struct DirectionOKRPageHost: ViewModifier {
    let directionID: String
    let store: DirectionOKRStore
    @State private var hostScope: DirectionOKRHostSnapshot?

    func body(content: Content) -> some View {
        content
            .background {
                DirectionOKRHostScopeWatcher(directionID: directionID) { next in
                    if hostScope != next {
                        hostScope = next
                        if next?.scope != store.scope {
                            store.setScope(next?.scope, client: nil)
                        }
                    }
                }
            }
            .task(id: hostScope?.scope) {
                await bindAndLoad(hostScope)
            }
    }

    private func bindAndLoad(_ snapshot: DirectionOKRHostSnapshot?) async {
        guard let snapshot, let api = AppModel.shared.api else {
            store.setScope(nil, client: nil)
            return
        }
        let transport = TasksKernelTransportAdapter.make(api: api)
        let client = TaskWorkspaceClient(transport: transport, manager: snapshot.scope.manager)
        let taskClient = CoreTasksClient(transport: transport)
        store.setScope(snapshot.scope, client: client, taskClient: taskClient)
        await store.load()
    }
}

// MARK: - Task board selected-direction card

struct DirectionOKRWorkspaceCard: View {
    let store: DirectionOKRStore
    var taskInfo: [String: DirectionOKRTaskInfo] = [:]
    var onOpenTask: ((String) -> Void)?

    var body: some View {
        if store.isUnavailable {
            EmptyView()
        } else if let snapshot = store.snapshot, DirectionOKRContent.isVisible(snapshot) {
            DirectionOKRContent(
                snapshot: snapshot,
                store: store,
                taskInfo: taskInfo,
                onOpenTask: onOpenTask
            )
            .padding(Theme.Space.m)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("tasksKernel.workspace.board.okr")
        } else if store.snapshot == nil, let error = store.loadError {
            NoticeBanner(
                text: TasksKernelFormat.errorMessage(error),
                tone: .caution,
                symbol: Theme.Icon.error
            ) {
                Button(String(localized: "Retry [Direction OKR]")) {
                    Haptics.tap()
                    Task { await store.retry() }
                }
                .accessibilityIdentifier("direction-okr-retry")
            }
            .padding(Theme.Space.m)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        }
    }
}

/// Loads the selected direction's card. With no direction selected the store is cleared.
struct DirectionOKRWorkspaceHost: ViewModifier {
    let directionID: ConversationID?
    let manager: TaskManagerID
    let session: TasksKernelSession
    let store: DirectionOKRStore

    private var desiredScope: DirectionOKRScope? {
        guard let directionID, !directionID.rawValue.isEmpty,
              let accountID = session.accountScopeFingerprint else {
            return nil
        }
        return DirectionOKRScope(
            accountID: accountID,
            manager: manager,
            directionID: directionID
        )
    }

    func body(content: Content) -> some View {
        content.task(id: desiredScope) {
            guard let scope = desiredScope,
                  let client = session.makeTaskWorkspaceClient(for: manager) else {
                store.setScope(nil, client: nil)
                return
            }
            store.setScope(scope, client: client, taskClient: session.makeCoreTasksClient())
            await store.load()
        }
    }
}

// MARK: - All-directions overview

struct DirectionOKROverviewCard: View {
    let store: DirectionOKROverviewStore
    let onSelectDirection: (ConversationID) -> Void

    var body: some View {
        if store.isUnavailable {
            EmptyView()
        } else if let items = store.items, !items.isEmpty {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                header
                if let error = store.loadError {
                    NoticeBanner(
                        text: TasksKernelFormat.errorMessage(error),
                        tone: .caution,
                        symbol: Theme.Icon.error
                    ) {
                        Button(String(localized: "Retry [Direction OKR]")) {
                            Haptics.tap()
                            Task { await store.retry() }
                        }
                        .accessibilityIdentifier("direction-okr-overview-retry")
                    }
                    .accessibilityIdentifier("direction-okr-overview-error")
                }
                ForEach(items) { item in
                    DirectionOKROverviewRow(item: item, onSelect: onSelectDirection)
                }
            }
            .padding(Theme.Space.m)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("direction-okr-overview")
        } else if store.items == nil, let error = store.loadError {
            NoticeBanner(
                text: TasksKernelFormat.errorMessage(error),
                tone: .caution,
                symbol: Theme.Icon.error
            ) {
                Button(String(localized: "Retry [Direction OKR]")) {
                    Haptics.tap()
                    Task { await store.retry() }
                }
                .accessibilityIdentifier("direction-okr-overview-retry")
            }
            .padding(Theme.Space.m)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        }
    }

    private var header: some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(Theme.Icon.goal)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(Theme.accent)
            Text(String(localized: "Objectives across directions [Direction OKR]"))
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(.primary)
            Spacer(minLength: 0)
            if store.isLoading {
                ThemedMiniSpinner()
            }
        }
    }
}

private struct DirectionOKROverviewRow: View {
    let item: DirectionOKROverviewItem
    let onSelect: (ConversationID) -> Void

    var body: some View {
        Button {
            Haptics.tap()
            onSelect(ConversationID(item.directionID))
        } label: {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(alignment: .center, spacing: Theme.Space.xs) {
                    ThemedIcon(Theme.Icon.goal)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                    Text(item.directionName)
                        .font(Theme.Font.secondaryStrong)
                        .foregroundStyle(.primary)
                        .lineLimit(1)
                        .minimumScaleFactor(0.85)
                    Spacer(minLength: Theme.Space.xs)
                    if item.legacyChanged {
                        legacyHint
                    }
                    ThemedIcon(Theme.Icon.disclosure)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }

                if !item.objective.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Text(item.objective)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                        .fixedSize(horizontal: false, vertical: true)
                }

                if !item.keyResults.isEmpty {
                    FlowLayoutRow(spacing: Theme.Space.xs, lineSpacing: Theme.Space.xs) {
                        ForEach(item.keyResults) { kr in
                            DirectionOKROverviewKRChip(kr: kr)
                        }
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .tapTargetHeight()
        .accessibilityIdentifier("direction-okr-overview-direction-\(item.directionID)")
    }

    private var legacyHint: some View {
        HStack(spacing: Theme.Space.xxs) {
            ThemedIcon(Theme.Icon.info)
                .font(Theme.Font.label)
            Text(String(localized: "Legacy data changed [Direction OKR]"))
                .font(Theme.Font.label)
                .lineLimit(1)
        }
        .foregroundStyle(Theme.cautionText)
        .accessibilityIdentifier("direction-okr-overview-legacy-\(item.directionID)")
    }
}

private struct DirectionOKROverviewKRChip: View {
    let kr: DirectionOKROverviewKeyResult

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            if let status = kr.status, let label = DirectionOKRFormat.statusLabel(status) {
                Chip(text: label, look: DirectionOKRFormat.statusLook(status), compact: true)
            }
            if let scale = kr.scale?.trimmingCharacters(in: .whitespacesAndNewlines), !scale.isEmpty {
                Chip(text: scale, look: .neutral, compact: true)
            }
            Text(kr.title)
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
        .accessibilityIdentifier("direction-okr-overview-kr-\(kr.id)")
    }
}

struct DirectionOKROverviewHost: ViewModifier {
    let manager: TaskManagerID
    let session: TasksKernelSession
    let store: DirectionOKROverviewStore
    /// Board refresh / overview re-entry generation; bumps even while the scope is unchanged.
    var refreshToken: Int = 0

    private var scope: DirectionOKROverviewScope? {
        guard let accountID = session.accountScopeFingerprint else { return nil }
        return DirectionOKROverviewScope(accountID: accountID, manager: manager)
    }

    func body(content: Content) -> some View {
        content.task(id: OverviewTaskID(scope: scope, refreshToken: refreshToken)) {
            guard let scope,
                  let client = session.makeTaskWorkspaceClient(for: manager) else {
                store.setScope(nil, client: nil)
                return
            }
            store.setScope(scope, client: client)
            await store.load()
        }
    }

    private struct OverviewTaskID: Equatable {
        let scope: DirectionOKROverviewScope?
        let refreshToken: Int
    }
}

// MARK: - Shared content

struct DirectionOKRContent: View {
    let snapshot: DirectionOKRSnapshot
    let store: DirectionOKRStore
    var taskInfo: [String: DirectionOKRTaskInfo] = [:]
    var onOpenTask: ((String) -> Void)?

    static func isVisible(_ snapshot: DirectionOKRSnapshot) -> Bool {
        snapshot.okr?.enabled == true || snapshot.metrics?.enabled == true
    }

    static func headerTitle(_ snapshot: DirectionOKRSnapshot) -> String {
        if snapshot.okr?.enabled == true {
            return String(localized: "Direction objective [Direction OKR]")
        }
        return String(localized: "Independent observations [Direction OKR]")
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            if snapshot.legacyChanged && !store.legacyDismissed {
                legacyBanner
            }

            // A failed manual refresh keeps the last good snapshot and says so inline; 404/501/503 stay silent.
            if let error = store.loadError {
                refreshErrorBanner(error)
            }

            if let okr = snapshot.okr, okr.enabled {
                okrSection(okr)
            }

            if let metrics = snapshot.metrics, metrics.enabled {
                metricsSection(metrics)
            }
        }
        .id(snapshot.directionID)
    }

    private func refreshErrorBanner(_ error: any Error) -> some View {
        NoticeBanner(
            text: TasksKernelFormat.errorMessage(error),
            tone: .caution,
            symbol: Theme.Icon.error
        ) {
            Button(String(localized: "Retry [Direction OKR]")) {
                Haptics.tap()
                Task { await store.retry() }
            }
            .accessibilityIdentifier("direction-okr-refresh-retry")
        }
        .accessibilityIdentifier("direction-okr-refresh-error")
    }

    private var legacyBanner: some View {
        NoticeBanner(
            text: String(localized: "Historical data was changed in an older version. Current content stays as it is; only the direction lead can decide whether to update it. [Direction OKR]"),
            tone: .neutral,
            symbol: Theme.Icon.info,
            dismiss: { store.dismissLegacyNotice() }
        )
        .accessibilityIdentifier("direction-okr-legacy-banner")
    }

    @ViewBuilder
    private func okrSection(_ okr: DirectionOKRRecord) -> some View {
        header(
            title: String(localized: "Direction objective [Direction OKR]"),
            loading: store.isLoading
        )

        if !okr.objective.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            Text(okr.objective)
                .font(Theme.Font.bodyStrong)
                .foregroundStyle(.primary)
                .fixedSize(horizontal: false, vertical: true)
        }

        if !okr.guardrails.isEmpty {
            labelledList(
                title: String(localized: "Guardrails [Direction OKR]"),
                items: okr.guardrails,
                identifier: "direction-okr-guardrails"
            )
        }

        if !okr.outOfScope.isEmpty {
            labelledList(
                title: String(localized: "Out of scope [Direction OKR]"),
                items: okr.outOfScope,
                identifier: "direction-okr-out-of-scope"
            )
        }

        keyResultsList(okr.keyResults)
    }

    @ViewBuilder
    private func metricsSection(_ metrics: DirectionOKRMetrics) -> some View {
        if snapshot.okr?.enabled == true {
            ThemedRule()
            metricsTitle
        } else {
            // Metrics-only directions own the top of the card, so the section title carries the refresh control.
            header(
                title: String(localized: "Independent observations [Direction OKR]"),
                loading: store.isLoading
            )
        }
        descriptionText

        if metrics.metrics.isEmpty && metrics.table == nil {
            Text(String(localized: "No observations yet. [Direction OKR]"))
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
        }

        ForEach(metrics.metrics) { metric in
            DirectionOKRMetricCard(metric: metric, store: store)
        }

        if let table = metrics.table, !table.columns.isEmpty || !table.rows.isEmpty {
            DirectionOKRTableView(table: table)
        }
    }

    private var metricsTitle: some View {
        Text(String(localized: "Independent observations [Direction OKR]"))
            .font(Theme.Font.secondaryStrong)
            .foregroundStyle(.primary)
    }

    private var descriptionText: some View {
        Text(String(localized: "These readings are collected separately and are not linked to key results. [Direction OKR]"))
            .font(Theme.Font.caption)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func header(title: String, loading: Bool) -> some View {
        HStack(alignment: .center, spacing: Theme.Space.s) {
            Text(title)
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(.primary)
            Spacer(minLength: 0)
            Button {
                Haptics.tap()
                Task { await store.refresh() }
            } label: {
                ThemedIcon(Theme.Icon.retry)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.accent)
                    .tapTargetFrame()
                    .contentShape(.rect)
            }
            .buttonStyle(.borderless)
            .disabled(loading)
            .accessibilityLabel(Text(String(localized: "Refresh [Direction OKR]")))
            .accessibilityIdentifier("direction-okr-refresh")
        }
    }

    private func labelledList(title: String, items: [String], identifier: String) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(title)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
                .textCase(.uppercase)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                ForEach(items.indices, id: \.self) { index in
                    HStack(alignment: .top, spacing: Theme.Space.xs) {
                        Text("•")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                        Text(items[index])
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
        }
        .accessibilityIdentifier(identifier)
    }

    private func keyResultsList(_ keyResults: [DirectionOKRKeyResult]) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text(String(localized: "Key results [Direction OKR]"))
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(.primary)

            if keyResults.isEmpty {
                Text(String(localized: "No key results yet. [Direction OKR]"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            } else {
                ForEach(keyResults) { kr in
                    DirectionOKRKeyResultRow(
                        kr: kr,
                        store: store,
                        taskInfo: taskInfo,
                        onOpenTask: onOpenTask
                    )
                }
            }
        }
    }
}

private struct DirectionOKRKeyResultRow: View {
    let kr: DirectionOKRKeyResult
    let store: DirectionOKRStore
    var taskInfo: [String: DirectionOKRTaskInfo]
    var onOpenTask: ((String) -> Void)?

    @State private var expanded = false

    private var notesState: DirectionOKRPageState<DirectionOKRNote> {
        store.notesByKR[kr.id] ?? .init()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Button {
                Haptics.tap()
                withAnimation(Theme.Motion.state) { expanded.toggle() }
            } label: {
                HStack(alignment: .center, spacing: Theme.Space.xs) {
                    if let status = kr.status, let label = DirectionOKRFormat.statusLabel(status) {
                        Chip(text: label, look: DirectionOKRFormat.statusLook(status), compact: true)
                    }
                    if let scale = kr.scale?.trimmingCharacters(in: .whitespacesAndNewlines), !scale.isEmpty {
                        Chip(text: scale, look: .neutral, compact: true)
                    }
                    Text(kr.title)
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(.primary)
                        .multilineTextAlignment(.leading)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    ThemedIcon(expanded ? Theme.Icon.collapse : Theme.Icon.disclosure)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .tapTargetHeight()
            .accessibilityIdentifier("direction-okr-kr-toggle-\(kr.id)")
            .accessibilityValue(expanded
                                 ? String(localized: "Expanded")
                                 : String(localized: "Collapsed"))

            if expanded {
                VStack(alignment: .leading, spacing: Theme.Space.m) {
                    criteriaZone
                    notesZone
                    tasksZone
                }
                .padding(.top, Theme.Space.xs)
                .accessibilityElement(children: .contain)
                .accessibilityIdentifier("direction-okr-kr-detail-\(kr.id)")
            }
        }
        .padding(Theme.Space.m)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("direction-okr-kr-\(kr.id)")
    }

    private var criteriaZone: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            zoneTitle(String(localized: "Acceptance criteria [Direction OKR]"))
            if kr.criteria.isEmpty {
                Text(String(localized: "No acceptance criteria listed. [Direction OKR]"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            } else {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(kr.criteria.indices, id: \.self) { index in
                        HStack(alignment: .top, spacing: Theme.Space.xs) {
                            Text("•").font(Theme.Font.caption).foregroundStyle(.secondary)
                            Text(kr.criteria[index])
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                }
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("direction-okr-kr-criteria-\(kr.id)")
    }

    private var notesZone: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            zoneTitle(String(localized: "Progress notes [Direction OKR]"))
            if notesState.items.isEmpty {
                Text(String(localized: "No progress notes yet. [Direction OKR]"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            } else {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(notesState.items) { note in
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(note.text)
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                            if let at = note.at {
                                Text(WhenText.text(of: at))
                                    .font(Theme.Font.label)
                                    .foregroundStyle(.secondary)
                            }
                        }
                        .padding(Theme.Space.s)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                        .accessibilityIdentifier("direction-okr-note-\(note.id)")
                    }
                }
            }

            if notesState.hasMore && !notesState.items.isEmpty {
                loadMoreButton(
                    title: notesState.isLoading
                        ? String(localized: "Loading more… [Direction OKR]")
                        : String(localized: "Load more [Direction OKR]"),
                    identifier: "direction-okr-notes-load-more-\(kr.id)",
                    loading: notesState.isLoading || store.isLoading
                ) {
                    Task { await store.loadMoreNotes(krID: kr.id) }
                }
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("direction-okr-kr-notes-\(kr.id)")
    }

    private var tasksZone: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            zoneTitle(String(localized: "Linked tasks [Direction OKR]"))
            if kr.linkedTaskIDs.isEmpty {
                Text(String(localized: "No linked tasks. [Direction OKR]"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            } else {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(kr.linkedTaskIDs, id: \.self) { taskID in
                        DirectionOKRLinkedTaskRow(
                            taskID: taskID,
                            known: taskInfo[taskID],
                            fetched: store.linkedTasks[taskID],
                            generation: store.snapshotGeneration,
                            store: store,
                            onOpenTask: onOpenTask
                        )
                    }
                }
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("direction-okr-kr-tasks-\(kr.id)")
    }

    private func zoneTitle(_ text: String) -> some View {
        Text(text)
            .font(Theme.Font.captionStrong)
            .foregroundStyle(.secondary)
            .textCase(.uppercase)
    }

    private func loadMoreButton(
        title: String,
        identifier: String,
        loading: Bool,
        action: @escaping () -> Void
    ) -> some View {
        Button(action: action) {
            HStack(spacing: Theme.Space.xs) {
                if loading { ThemedMiniSpinner() }
                Text(title)
                    .font(Theme.Font.captionStrong)
            }
            .frame(maxWidth: .infinity)
        }
        .buttonStyle(.borderless)
        .tapTargetHeight()
        .disabled(loading)
        .accessibilityIdentifier(identifier)
    }
}

/// One linked task row: the live workspace mapping wins; otherwise the store's on-demand detail is shown, and
/// before it arrives (or after a 404/failure) the row stays an inert short-ID placeholder.
private struct DirectionOKRLinkedTaskRow: View {
    let taskID: String
    let known: DirectionOKRTaskInfo?
    let fetched: DirectionOKRLinkedTask?
    let generation: Int
    let store: DirectionOKRStore
    var onOpenTask: ((String) -> Void)?

    private var resolved: DirectionOKRTaskInfo? {
        if let known { return known }
        guard let fetched else { return nil }
        return DirectionOKRTaskInfo(
            id: fetched.id,
            title: fetched.title,
            status: TasksKernelFormat.phaseTitle(fetched.phase)
        )
    }

    var body: some View {
        Group {
            if let task = resolved {
                Button {
                    Haptics.tap()
                    onOpenTask?(taskID)
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.todo)
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                        Text(task.title)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.primary)
                            .lineLimit(2)
                            .fixedSize(horizontal: false, vertical: true)
                            .frame(maxWidth: .infinity, alignment: .leading)
                        if let status = task.status, !status.isEmpty {
                            Text(status)
                                .font(Theme.Font.label)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                        }
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .tapTargetHeight()
                .accessibilityIdentifier("direction-okr-linked-task-\(taskID)")
            } else {
                Text(String(format: String(localized: "Task %@ [Direction OKR]"),
                            DirectionOKRModel.shortTaskID(taskID)))
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier("direction-okr-linked-task-placeholder-\(taskID)")
            }
        }
        // Re-run when the snapshot generation changes (refresh/scope switch clears the store's details), while the KR is
        // expanded, or when the task drops out of the live mapping (a tree update can remove a completed task). The
        // known/fetched guards make the request idempotent; the store dedupes per generation.
        .task(id: LinkedTaskTaskID(taskID: taskID, generation: generation, isKnown: known != nil)) {
            guard known == nil, fetched == nil else { return }
            await store.loadLinkedTask(id: taskID)
        }
    }
}

private struct LinkedTaskTaskID: Hashable {
    let taskID: String
    let generation: Int
    let isKnown: Bool
}

private struct DirectionOKRMetricCard: View {
    let metric: DirectionOKRMetric
    let store: DirectionOKRStore

    private var state: DirectionOKRPageState<DirectionOKRMetricPoint> {
        store.pointsByMetric[metric.id] ?? .init()
    }

    private var presentation: DirectionOKRMetricPresentation? {
        store.metricPresentations[metric.id]
    }

    private var latest: DirectionOKRMetricPoint? {
        // The store orders points and caches the presentation; items stay ordered as a fallback.
        presentation?.latest ?? state.items.first
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.xs) {
                Text(metric.title)
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(.primary)
                    .fixedSize(horizontal: false, vertical: true)
                if let unit = metric.unit?.trimmingCharacters(in: .whitespacesAndNewlines), !unit.isEmpty {
                    Chip(text: unit, look: .neutral, compact: true)
                }
            }

            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Text(DirectionOKRFormat.value(latest?.value, unit: metric.unit))
                    .font(Theme.Font.title)
                    .foregroundStyle(.primary)
                    .monospacedDigit()
                    .accessibilityIdentifier("direction-okr-metric-value-\(metric.id)")
                if let at = latest?.at {
                    Text(WhenText.text(of: at))
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
            }

            HStack(spacing: Theme.Space.l) {
                fact(String(localized: "Baseline [Direction OKR]"),
                     value: DirectionOKRFormat.value(metric.baseline, unit: metric.unit))
                fact(String(localized: "Target [Direction OKR]"),
                     value: DirectionOKRFormat.value(metric.target, unit: metric.unit))
            }

            if let presentation, presentation.chartValues.count > 1 {
                DirectionOKRTrendChart(
                    values: presentation.chartValues,
                    lowerBound: presentation.lowerBound,
                    upperBound: presentation.upperBound
                )
                    .frame(height: Theme.Size.box56)
                    .accessibilityLabel(Text(String(
                        format: String(localized: "Trend for %@ [Direction OKR]"),
                        metric.title
                    )))
            } else {
                Text(String(localized: "No trend points yet. [Direction OKR]"))
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            }

            if state.hasMore {
                Button {
                    Haptics.tap()
                    Task { await store.loadMorePoints(metricID: metric.id) }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        if state.isLoading { ThemedMiniSpinner() }
                        Text(state.isLoading
                             ? String(localized: "Loading more… [Direction OKR]")
                             : String(localized: "Load more readings [Direction OKR]"))
                            .font(Theme.Font.captionStrong)
                    }
                    .frame(maxWidth: .infinity)
                }
                .buttonStyle(.borderless)
                .tapTargetHeight()
                .disabled(state.isLoading || store.isLoading)
                .accessibilityIdentifier("direction-okr-points-load-more-\(metric.id)")
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("direction-okr-metric-\(metric.id)")
    }

    private func fact(_ label: String, value: String) -> some View {
        HStack(spacing: Theme.Space.xs) {
            Text(label)
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
            Text(value)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(.primary)
                .monospacedDigit()
        }
    }
}

private struct DirectionOKRTrendChart: View {
    let values: [Double]
    let lowerBound: Double
    let upperBound: Double

    var body: some View {
        Chart {
            ForEach(Array(values.enumerated()), id: \.offset) { index, value in
                AreaMark(
                    x: .value("x", index),
                    yStart: .value("floor", lowerBound),
                    yEnd: .value("value", value)
                )
                .foregroundStyle(LinearGradient(
                    colors: [Theme.accent.opacity(0.22), Theme.accent.opacity(0.02)],
                    startPoint: .top,
                    endPoint: .bottom
                ))
                .interpolationMethod(.monotone)

                LineMark(
                    x: .value("x", index),
                    y: .value("value", value)
                )
                .foregroundStyle(Theme.accent)
                .interpolationMethod(.monotone)
                .lineStyle(StrokeStyle(lineWidth: Theme.Size.lineMedium, lineCap: .round, lineJoin: .round))
            }
        }
        .chartXAxis(.hidden)
        .chartYAxis(.hidden)
        .chartLegend(.hidden)
        .chartYScale(domain: lowerBound...upperBound)
        .chartXScale(domain: 0...max(values.count - 1, 1))
    }
}

private struct DirectionOKRTableView: View {
    let table: DirectionOKRMetricTable

    var body: some View {
        let columnCount = DirectionOKRModel.tableColumnCount(table)
        return VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if let title = table.title?.trimmingCharacters(in: .whitespacesAndNewlines), !title.isEmpty {
                Text(title)
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(.primary)
            }
            ScrollView(.horizontal, showsIndicators: true) {
                VStack(alignment: .leading, spacing: 0) {
                    if !table.columns.isEmpty {
                        row(table.columns, columnCount: columnCount, header: true)
                        ThemedRule()
                    }
                    ForEach(table.rows.indices, id: \.self) { rowIndex in
                        row(table.rows[rowIndex], columnCount: columnCount, header: false)
                        if rowIndex < table.rows.count - 1 { ThemedRule() }
                    }
                }
            }
            .accessibilityLabel(Text(String(localized: "Observation table [Direction OKR]")))
            .accessibilityIdentifier("direction-okr-metrics-table")
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }

    private func row(_ cells: [String], columnCount: Int, header: Bool) -> some View {
        HStack(alignment: .top, spacing: Theme.Space.l) {
            ForEach(0..<columnCount, id: \.self) { columnIndex in
                Text(columnIndex < cells.count ? cells[columnIndex] : "")
                    .font(header ? Theme.Font.captionStrong : Theme.Font.caption)
                    .foregroundStyle(header ? .secondary : .primary)
                    .frame(minWidth: Theme.Size.box80, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(.vertical, Theme.Space.xs)
    }
}

// MARK: - Narrow AppModel scope watcher

private nonisolated struct DirectionOKRHostSnapshot: Equatable, Sendable {
    let scope: DirectionOKRScope
}

private struct DirectionOKRHostScopeWatcher: View {
    @Environment(AppModel.self) private var app
    let directionID: String
    let onChange: (DirectionOKRHostSnapshot?) -> Void

    private var snapshot: DirectionOKRHostSnapshot? {
        guard let hub = app.hub, !directionID.isEmpty else { return nil }
        let managerRaw: String
        if let roster = app.managerRoster, roster.isMulti {
            managerRaw = roster.owner(app.assistantManagerID)
        } else if let current = app.currentAssistant?.id, !current.isEmpty {
            managerRaw = current
        } else if let def = app.managerRoster?.defaultID, !def.isEmpty {
            managerRaw = def
        } else {
            return nil
        }
        let digest = SHA256.hash(data: Data(hub.config.token.utf8))
        let fingerprint = digest.prefix(8).map { String(format: "%02x", $0) }.joined()
        let accountID = "\(hub.group)|\(hub.config.url.absoluteString)|\(fingerprint)"
        let scope = DirectionOKRScope(
            accountID: accountID,
            manager: TaskManagerID(managerRaw),
            directionID: ConversationID(directionID)
        )
        return DirectionOKRHostSnapshot(scope: scope)
    }

    var body: some View {
        Color.clear
            .onChange(of: snapshot, initial: true) { _, next in
                onChange(next)
            }
    }
}
#endif
