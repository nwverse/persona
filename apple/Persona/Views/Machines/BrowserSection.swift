import Foundation
import PersonaWire
import SwiftUI

/// Browser (ego lite or a local Chromium CDP browser) on a computer's page while the hub's plugin ego is on
/// (docs/plans/plan-ego-browser.md): the switch that lets the assistant drive its browser, and how far that is, with
/// copy that follows the machine's OS. macOS installs ego lite with first-run setup steps; Windows installs ego lite
/// with winget or manual setup; Linux uses a local Chromium CDP browser without install steps; unknown systems get
/// generic copy. The node is asked again when the page opens, and every few seconds while a job runs or the setup is
/// under way.
struct BrowserSection: View {
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase
    let ref: MachineRef
    var browser: MachineBrowser
    var online: Bool
    /// The machine's reported OS. An absent or blank OS falls back to macOS for older hubs; a reported
    /// unrecognized OS gets generic copy, never macOS copy.
    var os: String?
    @State private var fresh: MachineBrowser?
    @State private var saving = false
    @State private var asking = false
    @State private var checking = false

    private var shown: MachineBrowser { fresh ?? browser }
    private var browserOS: BrowserOS { .forSection(os) }
    private var copy: BrowserCopy { BrowserCopy(os: browserOS) }

    /// Asked again every few seconds: a job runs, or the setup was opened on the computer and is not done yet.
    private var watching: Bool { BrowserGuide.watching(shown, online: online, os: browserOS) }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            Text("Browser").font(Theme.Font.heading).padding(.horizontal, Theme.Space.xs)
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                Toggle(isOn: Binding(get: { shown.enabled }, set: { on in Task { await set(on) } })) {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text("Let the Assistant Use This Browser").font(Theme.Font.body).lineLimit(1).minimumScaleFactor(0.8)
                        Text(copy.allowDetail).font(Theme.Font.label).foregroundStyle(.secondary)
                    }
                }
                .disabled(saving || !online)
                .accessibilityIdentifier("browser-switch")
                if shown.enabled {
                    Divider()
                    state
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .card()
        }
        .task(id: online && shown.enabled) {
            if online && shown.enabled { await refresh() }
        }
        // Only while the page is in front: not behind another tab or with the app in the background.
        .tabActiveTask(id: watching && phase == .active) {
            guard phase == .active else { return }
            while watching, !Task.isCancelled {
                try? await Task.sleep(for: .seconds(2))
                await refresh()
            }
        }
    }

    // MARK: State

    @ViewBuilder private var state: some View {
        let b = shown
        let c = copy
        switch BrowserGuide.view(b, online: online, os: browserOS).phase {
        case .offline:
            line(String(localized: "Machine is offline. Available once it's connected."), ok: false)
        case .installing(let step):
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                HStack(spacing: Theme.Space.s) {
                    ProgressView().controlSize(.small)
                    Text(step ?? String(localized: "Installing…")).font(Theme.Font.secondary).fixedSize(horizontal: false, vertical: true)
                }
                .accessibilityElement(children: .combine)
                .accessibilityIdentifier("browser-status")
                action(String(localized: "Cancel"), "cancel", identifier: "browser-cancel")
            }
        case .install(let failed, let error, let retry):
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if failed {
                    line(c.installFailure(error), ok: false)
                } else {
                    line(c.notInstalled, ok: false)
                }
                Text(c.installDetail)
                    .font(Theme.Font.label).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                action(retry ? String(localized: "Reinstall") : String(localized: "Install ego lite"), "install", prominent: true, identifier: "browser-install")
            }
        case .setup(let opened, let running):
            setUpGuide(b, copy: c, opened: opened, running: running)
        case .unready(let note):
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                line(note ?? c.notReady, ok: false)
                if let hint = c.unreadyHint {
                    Text(hint).font(Theme.Font.label).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("browser-hint")
                }
                recheckButton
            }
        case .ready(let version):
            readyList(b, copy: c, version: version)
        }
    }

    /// Its first-run setup, done on the computer: numbered steps in ego's own words, Open ego lite, VNC, Check Again.
    private func setUpGuide(_ b: MachineBrowser, copy c: BrowserCopy, opened: Bool, running: Bool) -> some View {
        let steps = BrowserGuide.setUpSteps(b, os: browserOS)
        return VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                if running { ProgressView().controlSize(.small) } else {
                    ThemedIcon(Theme.Icon.error).foregroundStyle(Theme.caution)
                }
                Text(opened ? c.setupOpened : c.setupNeeded)
                    .font(Theme.Font.secondary).fixedSize(horizontal: false, vertical: true)
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("browser-status")
            stepList(steps)
            HStack(spacing: Theme.Space.s) {
                action(String(localized: "Open ego lite"), "open", prominent: !vnc(b), identifier: "browser-open")
                if vnc(b) { look(prominent: true) }
                recheckButton
            }
        }
    }

    /// Ready in green, then what else there is: the browser data imported, its usage statistics.
    private func readyList(_ b: MachineBrowser, copy c: BrowserCopy, version: String?) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            line(c.readyText(version), ok: true)
            stepList(BrowserGuide.readySteps(b, os: browserOS))
            if b.analytics == "on" { recheckButton }
        }
    }

    private func stepList(_ steps: [GrantGuide.Step]) -> some View {
        ForEach(steps) { step in
            Label {
                Text(step.text).font(Theme.Font.label).foregroundStyle(step.done ? Color.secondary : Color.primary)
                    .fixedSize(horizontal: false, vertical: true)
            } icon: {
                if step.done {
                    ThemedIcon(Theme.Icon.success).foregroundStyle(Theme.positive)
                } else {
                    Text("\(GrantGuide.number(of: step, in: steps))").font(Theme.Font.labelStrong.monospacedDigit()).foregroundStyle(Theme.accent)
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("browser-step-\(step.id)")
            .accessibilityValue(step.done ? String(localized: "Done [Task Sheets f28461]") : String(localized: "To do"))
        }
    }

    private func line(_ text: String, ok: Bool) -> some View {
        Label {
            Text(text).font(Theme.Font.secondary).foregroundStyle(ok ? Color.primary : Color.secondary)
                .fixedSize(horizontal: false, vertical: true)
        } icon: {
            ThemedIcon(ok ? Theme.Icon.success : Theme.Icon.error).foregroundStyle(ok ? Theme.positive : Theme.caution)
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("browser-status")
    }

    private func action(_ title: String, _ what: String, prominent: Bool = false, identifier: String) -> some View {
        Button { Task { await run(what) } } label: {
            Text(title).font(Theme.Font.labelStrong).lineLimit(1)
        }
        .themedButton(prominent: prominent)
        .disabled(asking)
        .accessibilityIdentifier(identifier)
    }

    private var recheckButton: some View {
        Button { Task { await recheck() } } label: {
            if checking { ProgressView().controlSize(.small) } else { Text("Check Again [Browser Section 953cf0]").font(Theme.Font.labelStrong).lineLimit(1) }
        }
        .themedButton()
        .disabled(checking)
        .accessibilityIdentifier("browser-recheck")
    }

    /// VNC can be offered: the screen-share module is active (`LiveScreen`) and the Mac's Screen Sharing answers.
    /// Windows and Linux have no Screen Sharing, so only a Mac shows this button.
    private func vnc(_ b: MachineBrowser) -> Bool {
        BrowserGuide.showsVNC(b, os: browserOS, liveScreenAvailable: model.liveScreen != nil)
    }

    /// VNC: the Mac's live screen, where ego's setup is done from the phone.
    private func look(prominent: Bool) -> some View {
        Button {
            model.liveScreen?.openVNC(ref, from: nil)
        } label: {
            Label("VNC", systemImage: Theme.Icon.screen).font(Theme.Font.labelStrong).lineLimit(1)
        }
        .themedButton(prominent: prominent)
        .accessibilityIdentifier("browser-screen")
    }

    // MARK: Calls

    private func refresh() async {
        guard let api = model.api(ref.group) else { return }
        if let b = try? await api.browser(machine: ref.id) { fresh = b }
    }

    private func recheck() async {
        checking = true
        defer { checking = false }
        await refresh()
    }

    private func set(_ on: Bool) async {
        guard let api = model.api(ref.group) else { return }
        saving = true
        defer { saving = false }
        do {
            fresh = try await api.setBrowser(machine: ref.id, enabled: on)
            Haptics.success()
        } catch {
            if let m = error.shown { model.toast = Toast(on ? String(localized: "Couldn't turn on: \(m)") : String(localized: "Couldn't turn off: \(m)"), style: .error) }
        }
    }

    private func run(_ what: String) async {
        guard let api = model.api(ref.group) else { return }
        asking = true
        defer { asking = false }
        do {
            fresh = try await api.browserJob(machine: ref.id, what)
        } catch {
            if let m = error.shown { model.toast = Toast(m, style: .error) }
        }
    }
}

/// The OS family the browser section reads: `darwin`, `linux`, `windows`, or `unknown`.
nonisolated enum BrowserOS: String, Sendable, CaseIterable {
    case darwin, linux, windows, unknown

    /// Machine.os (runtime.GOOS, or `macos`) as the browser section's OS family; anything else or absent is `unknown`.
    static func normalize(_ os: String?) -> BrowserOS {
        let value = (os ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if value == "darwin" || value == "macos" || value == "mac" { return .darwin }
        if value == "linux" { return .linux }
        if value.hasPrefix("win") { return .windows }
        return .unknown
    }

    /// The OS family the Browser section uses. An absent or blank OS falls back to `darwin` so a Mac on an older hub
    /// (before Machine.os) keeps its macOS copy and inline VNC entry; a reported unrecognized OS stays `unknown`.
    static func forSection(_ os: String?) -> BrowserOS {
        let trimmed = (os ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? .darwin : normalize(trimmed)
    }
}

/// Localized lookups in an explicit locale for pure tests; nil uses the running app's language.
nonisolated struct BrowserWords: Sendable {
    var locale: Locale?

    func callAsFunction(_ value: String.LocalizationValue) -> String {
        guard let locale else { return String(localized: value) }
        var resource = LocalizedStringResource(value)
        resource.locale = locale
        return String(localized: resource)
    }
}

/// The Browser section's words for one OS family, so Windows, Linux and unknown computers never show macOS-only copy.
nonisolated struct BrowserCopy: Sendable {
    let os: BrowserOS
    private let words: BrowserWords
    let allowDetail: String
    let installDetail: String
    let notInstalled: String
    let setupOpened: String
    let setupNeeded: String
    let notReady: String
    let unreadyHint: String?
    let ready: String
    let readySetup: String
    let readyImport: String
    let readyImportNone: String
    let analyticsOn: String
    let analyticsOff: String
    let stepOpen: String?
    let stepImport: String?
    let stepFinish: String?
    let stepRecheck: String?
    let readyLinuxCDP: String?

    init(os: BrowserOS, locale: Locale? = nil) {
        let w = BrowserWords(locale: locale)
        self.os = os
        self.words = w
        switch os {
        case .darwin:
            allowDetail = w("Opens pages, taps, fills forms and takes screenshots through ego lite")
            installDetail = w("Downloads the installer from ego's website, checks Citro Labs' signature and Apple's notarization, then installs it in Applications.")
            notInstalled = w("ego lite isn't installed on this Mac yet")
            setupOpened = w("ego lite is open on that Mac. Follow the steps below to finish its first-run setup.")
            setupNeeded = w("ego lite is installed. Its first-run setup still needs to be finished.")
            notReady = w("ego-browser isn't working yet")
            unreadyHint = nil
            ready = w("Ready · the assistant can use this browser")
            readySetup = w("First-run setup is done")
            readyImport = w("Data from another browser was imported; the assistant can use those sites' sign-ins")
            readyImportNone = w("No data was imported from another browser: sign in to the sites you need in ego lite first")
            analyticsOn = w("Turn off ego's usage statistics: in ego lite on that Mac, open Settings › Sync and services and turn off “Automatically sends usage statistics and crash reports to Citro Labs”")
            analyticsOff = w("ego's usage statistics are off")
            stepOpen = w("Tap Open ego lite and it opens on that Mac (with Screen Sharing on, you can use VNC to work on it from your phone)")
            stepImport = w("In the first-run setup, choose to import data from Chrome (or another browser): your site sign-ins come along. macOS asks for the keychain password several times; enter that Mac's login password each time. You can skip importing")
            stepFinish = w("Finish the first-run setup; it installs the ego-browser command")
            stepRecheck = w("Come back here and tap Check Again")
            readyLinuxCDP = nil
        case .windows:
            allowDetail = w("Opens pages, taps, fills forms and takes screenshots through ego lite on this Windows computer")
            installDetail = w("Installs ego lite with winget when it is available. If winget is missing or fails, install ego lite manually from https://lite.ego.app/, finish its first-time setup, and check again.")
            notInstalled = w("ego lite isn't installed on this Windows computer yet")
            setupOpened = w("ego lite is open on that Windows computer. Follow the steps below to finish its first-run setup.")
            setupNeeded = w("ego lite is installed. Its first-run setup still needs to be finished.")
            notReady = w("ego-browser isn't working yet")
            unreadyHint = w("Keep that Windows computer unlocked and signed in while ego lite runs, then tap Check Again.")
            ready = w("Ready · the assistant can use this Windows computer's browser")
            readySetup = w("First-run setup is done")
            readyImport = w("Data from another browser was imported; the assistant can use those sites' sign-ins")
            readyImportNone = w("No data was imported from another browser: sign in to the sites you need in ego lite first")
            analyticsOn = w("Turn off ego's usage statistics: in ego lite on that Windows computer, open Settings › Sync and services and turn off “Automatically sends usage statistics and crash reports to Citro Labs”")
            analyticsOff = w("ego's usage statistics are off")
            stepOpen = w("Tap Open ego lite and it opens on that Windows computer. Keep that computer unlocked and signed in; if the live screen is available for this computer, use it to work on it from here")
            stepImport = w("In the first-run setup, choose to import data from Chrome (or another browser): your site sign-ins come along. You can skip importing")
            stepFinish = w("Finish the first-run setup; it installs the ego-browser command")
            stepRecheck = w("Come back here and tap Check Again")
            readyLinuxCDP = nil
        case .unknown:
            allowDetail = w("Opens pages, taps, fills forms and takes screenshots in the browser on this computer")
            installDetail = w("Installs ego lite on this computer. If the install does not work, install ego lite manually from https://lite.ego.app/, finish its first-time setup, and check again.")
            notInstalled = w("ego lite isn't installed on this computer yet")
            setupOpened = w("ego lite is open on that computer. Follow the steps below to finish its first-run setup.")
            setupNeeded = w("ego lite is installed. Its first-run setup still needs to be finished.")
            notReady = w("The browser isn't working yet")
            unreadyHint = nil
            ready = w("Ready · the assistant can use this computer's browser")
            readySetup = w("First-run setup is done")
            readyImport = w("Data from another browser was imported; the assistant can use those sites' sign-ins")
            readyImportNone = w("No data was imported from another browser: sign in to the sites you need in ego lite first")
            analyticsOn = w("Turn off ego's usage statistics: in ego lite on that computer, open Settings › Sync and services and turn off “Automatically sends usage statistics and crash reports to Citro Labs”")
            analyticsOff = w("ego's usage statistics are off")
            stepOpen = w("Tap Open ego lite and it opens on that computer. If the live screen is available for this computer, use it to work on it from here")
            stepImport = w("In the first-run setup, choose to import data from Chrome (or another browser): your site sign-ins come along. You can skip importing")
            stepFinish = w("Finish the first-run setup; it installs the ego-browser command")
            stepRecheck = w("Come back here and tap Check Again")
            readyLinuxCDP = nil
        case .linux:
            allowDetail = w("Opens pages, taps, fills forms and takes screenshots through the local Chromium browser")
            installDetail = w("Installs ego lite on this computer. If the install does not work, install ego lite manually from https://lite.ego.app/, finish its first-time setup, and check again.")
            notInstalled = w("ego lite isn't installed on this computer yet")
            setupOpened = w("ego lite is open on that computer. Follow the steps below to finish its first-run setup.")
            setupNeeded = w("ego lite is installed. Its first-run setup still needs to be finished.")
            notReady = w("The local Chromium CDP browser isn't ready yet")
            unreadyHint = w("Linux computers use a local Chromium browser over the Chrome DevTools Protocol (CDP). Start Chromium with --remote-debugging-port=<port> --remote-debugging-address=127.0.0.1, or set PERSONA_BROWSER_CDP_PORT or PERSONA_BROWSER_CDP_URL on that computer, then tap Check Again. To take over a sign-in, use the live screen (VNC) for this computer when its desktop is available, or import cookies under Browser Sign-ins.")
            ready = w("Ready · the assistant can use this Linux computer's browser")
            readySetup = w("First-run setup is done")
            readyImport = w("Data from another browser was imported; the assistant can use those sites' sign-ins")
            readyImportNone = w("No data was imported from another browser: sign in to the sites you need in ego lite first")
            analyticsOn = w("Turn off ego's usage statistics: in ego lite on that computer, open Settings › Sync and services and turn off “Automatically sends usage statistics and crash reports to Citro Labs”")
            analyticsOff = w("ego's usage statistics are off")
            stepOpen = nil
            stepImport = nil
            stepFinish = nil
            stepRecheck = nil
            readyLinuxCDP = w("Local Chromium CDP browser is connected")
        }
    }

    func installFailure(_ error: String?) -> String {
        guard let error else { return words("Couldn't install: the installation failed") }
        return words("Didn't install: \(error)")
    }

    func readyText(_ version: String?) -> String {
        switch (os, version) {
        case (.darwin, let v?): return words("Ready · the assistant can use this browser · ego lite \(v)")
        case (.windows, let v?): return words("Ready · the assistant can use this Windows computer's browser · ego lite \(v)")
        case (.unknown, let v?): return words("Ready · the assistant can use this computer's browser · ego lite \(v)")
        case (.linux, let v?): return words("Ready · the assistant can use this Linux computer's browser · \(v)")
        default: return ready
        }
    }
}

/// What the Browser section shows below the switch; matches the web's browserView state machine.
nonisolated struct BrowserView: Equatable, Sendable {
    enum Phase: Equatable, Sendable {
        case offline
        case installing(step: String?)
        case install(failed: Bool, error: String?, retry: Bool)
        case setup(opened: Bool, running: Bool)
        case unready(note: String?)
        case ready(version: String?)
    }

    var os: BrowserOS
    var phase: Phase
}

/// OS-aware browser copy, setup and state for the machine page (RFC #51834 Stage 5).
nonisolated enum BrowserGuide {
    static func view(_ b: MachineBrowser, online: Bool, os: BrowserOS) -> BrowserView {
        guard online else { return BrowserView(os: os, phase: .offline) }
        // Linux uses a local Chromium CDP browser: there is no ego lite install or first-run setup to offer.
        if os == .linux {
            if b.ready { return BrowserView(os: os, phase: .ready(version: b.version)) }
            return BrowserView(os: os, phase: .unready(note: b.note))
        }
        if let job = b.job, job.running, job.kind == "install" {
            return BrowserView(os: os, phase: .installing(step: job.step))
        }
        if !b.installed {
            let failed = b.job?.kind == "install" && b.job?.state == "failed"
            return BrowserView(os: os, phase: .install(failed: failed, error: failed ? b.job?.error : nil, retry: b.job?.state == "failed"))
        }
        if !b.setUp {
            return BrowserView(os: os, phase: .setup(opened: b.job?.kind == "open", running: b.job?.running == true))
        }
        if !b.ready {
            return BrowserView(os: os, phase: .unready(note: b.note))
        }
        return BrowserView(os: os, phase: .ready(version: b.version))
    }

    /// Inline VNC is offered only on a Mac with Screen Sharing on and the live screen module available.
    static func showsVNC(_ b: MachineBrowser, os: BrowserOS, liveScreenAvailable: Bool) -> Bool {
        os == .darwin && b.screenSharing && liveScreenAvailable
    }

    /// Asked again every 2 s: a job runs, or the setup was opened on the computer and is not done yet.
    /// Linux has no ego lite install or setup jobs.
    static func watching(_ b: MachineBrowser, online: Bool, os: BrowserOS) -> Bool {
        guard online, b.enabled, os != .linux else { return false }
        if b.job?.running == true { return true }
        return b.installed && !b.setUp && b.job?.kind == "open"
    }

    static func setUpSteps(_ b: MachineBrowser, os: BrowserOS = .darwin, locale: Locale? = nil) -> [GrantGuide.Step] {
        guard os != .linux else { return [] }
        let copy = BrowserCopy(os: os, locale: locale)
        return [
            GrantGuide.Step(id: "open", done: false, text: copy.stepOpen ?? ""),
            GrantGuide.Step(id: "import", done: false, text: copy.stepImport ?? ""),
            GrantGuide.Step(id: "finish", done: false, text: copy.stepFinish ?? ""),
            GrantGuide.Step(id: "recheck", done: false, text: copy.stepRecheck ?? ""),
        ]
    }

    static func readySteps(_ b: MachineBrowser, os: BrowserOS = .darwin, locale: Locale? = nil) -> [GrantGuide.Step] {
        let copy = BrowserCopy(os: os, locale: locale)
        if os == .linux {
            return [GrantGuide.Step(id: "setup", done: true, text: copy.readyLinuxCDP ?? "")]
        }
        var out = [GrantGuide.Step(id: "setup", done: true, text: copy.readySetup)]
        out.append(b.imported
            ? GrantGuide.Step(id: "import", done: true, text: copy.readyImport)
            : GrantGuide.Step(id: "import", done: true, text: copy.readyImportNone))
        switch b.analytics {
        case "on":
            out.append(GrantGuide.Step(id: "analytics", done: false, text: copy.analyticsOn))
        case "off":
            out.append(GrantGuide.Step(id: "analytics", done: true, text: copy.analyticsOff))
        default:
            break
        }
        return out
    }
}
