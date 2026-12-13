import BeautifulUI
import SwiftUI

// The new-conversation page's call (docs/assistant/voice.md 6.14, #31254): the phone icon where there is no conversation
// yet. On the iPhone it is a system call that opens its conversation (`PersonaCalls.callOpening`: the call screen says
// "Calling…" at once). On the iPad, where the icon is the voice chat in the app, "Calling…" takes the composer's place
// at once (`VoiceDialingBar`), the hub's voice extension is asked, the page opens the conversation and moves to it, and
// the voice chat starts there, whose bar takes over.

/// The iPad's call from the new-conversation page, by hub (`StarterCall.group`): what the page shows while it calls,
/// and why the last one did not go ahead.
@MainActor @Observable final class StarterDialer {
    nonisolated enum Phase: Equatable, Sendable {
        /// The hub is asked and the conversation opens.
        case opening
        /// Still opening after `slowAfter` (the conversation's process takes a while to start on its computer).
        case slow
    }

    /// What the page shows by group: "Calling…" while a call from it is on its way; nil when none is.
    private(set) var dialing: [String: Phase] = [:]
    /// Why the last call from the page did not go ahead, by group (the page's alert). Once the page has moved to the
    /// conversation, a refusal is that conversation's (`started`'s `refused`), said on its page.
    var notes: [String: VoiceUnavailableNote] = [:]
    /// Each group's call on its way: a Cancel, or another call, makes an older one's answers stale.
    @ObservationIgnored private var attempts: [String: UUID] = [:]

    struct Deps {
        /// Asks the group's hub about voice and answers its side (no conversation yet: `VoiceAvailability.evaluate`'s
        /// `opens`).
        var check: @MainActor (String) async -> VoiceAvailability
        /// The note for an availability that is not available (Open Settings where there is something to set).
        var note: @MainActor (VoiceAvailability, String) -> VoiceUnavailableNote?
        /// Starts the voice chat in the conversation `key`: a refusal said at once, or nil; one after the start's wait
        /// goes to `refused`.
        var start: @MainActor (_ key: SessionKey, _ refused: @escaping @MainActor (VoiceUnavailableNote) -> Void) -> VoiceUnavailableNote?
        /// Says a refusal on the conversation's own page, once the page has moved there.
        var sayInConversation: @MainActor (SessionKey, VoiceUnavailableNote) -> Void
        var sleep: @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    }

    /// "Opening the conversation…" becomes "Still opening the conversation…" after this long (as the web's, 6.14).
    nonisolated static let slowAfter: Duration = .seconds(8)

    @ObservationIgnored let deps: Deps

    init(deps: Deps) {
        self.deps = deps
    }

    /// Calls from the page: "Calling…" at once, the hub's side asked, then the conversation opened (`starter.open`),
    /// the page moved to it (`show`) and the voice chat started there. A Cancel meanwhile leaves the page where it is
    /// (a conversation the hub opened anyway stays, empty and listed); a failure ends "Calling…" with its note.
    func call(_ starter: StarterCall) async {
        let group = starter.group
        guard dialing[group] == nil else { return }
        let attempt = UUID()
        attempts[group] = attempt
        notes[group] = nil
        dialing[group] = .opening
        let slow = Task { [weak self, sleep = deps.sleep] in
            await sleep(Self.slowAfter)
            guard !Task.isCancelled, let self, self.attempts[group] == attempt, self.dialing[group] == .opening else { return }
            self.dialing[group] = .slow
        }
        defer { slow.cancel() }

        let availability = await deps.check(group)
        guard attempts[group] == attempt else { return }
        guard availability.isAvailable else {
            return finish(group, attempt, note: deps.note(availability, group) ?? VoiceUnavailableNote.make(.unknown, extensionID: nil))
        }
        let key: SessionKey
        do {
            key = try await starter.open()
        } catch {
            return finish(group, attempt, note: .notOpened(error.shown))
        }
        guard attempts[group] == attempt else { return }
        starter.show(key)
        let say = deps.sayInConversation
        let note = deps.start(key) { say(key, $0) }
        finish(group, attempt, note: nil)
        if let note { say(key, note) }
    }

    /// Hang Up on "Calling…": the page stays where it is, and nothing is called.
    func cancel(group: String) {
        attempts[group] = nil
        dialing[group] = nil
    }

    private func finish(_ group: String, _ attempt: UUID, note: VoiceUnavailableNote?) {
        guard attempts[group] == attempt else { return }
        attempts[group] = nil
        dialing[group] = nil
        if let note { notes[group] = note }
    }
}

extension StarterDialer {
    /// The app's: the shared voice probe, the voice chat's start (`VoiceEntry.start`, in the app) and the conversation's
    /// notes (`ConversationVoiceState.notes`, which its page's composer says).
    static let shared = StarterDialer(deps: Deps(
        check: { group in
            if let api = AppModel.shared.api(group) { await VoiceSupport.shared.refresh(group: group, api: api) }
            return VoiceSupport.shared.availability(for: nil, group: group, opens: true)
        },
        note: { VoiceSupport.shared.unavailableNote($0, group: $1) },
        start: { key, refused in VoiceEntry.start(key, model: AppModel.shared, inApp: true, refused: refused) },
        sayInConversation: { key, note in ConversationVoiceState.shared.notes[key] = note }
    ))
}

/// "Calling…" in the composer's place on the iPad's new-conversation page while the conversation opens for the call
/// (docs/assistant/voice.md 6.14): shaped like the call's bar (`ComposerSurface`, the orb lapping as it connects, the red
/// hang-up), which takes its place once the conversation is open.
struct VoiceDialingBar: View {
    let phase: StarterDialer.Phase
    /// Who is called: the assistant's name as its top bar says it.
    let name: String
    let hangUp: () -> Void

    @Environment(\.buiTheme) private var theme

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            VoiceOrb(phase: .connecting)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text("Calling \(name)…")
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(ComposerInk.icon(theme))
                    .lineLimit(2)
                Text(phase == .slow ? String(localized: "Still opening the conversation…") : String(localized: "Opening the conversation…"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(ComposerInk.muted(theme))
                    .lineLimit(2)
                    .accessibilityIdentifier("voice-dialing-line")
            }
            .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            Button {
                Haptics.tap()
                hangUp()
            } label: {
                ThemedIcon(Theme.Icon.voiceEnd)
                    .font(Theme.Font.bodyHeavy)
                    .foregroundStyle(Theme.onSolid)
                    .scaledFrame(width: Theme.Size.wellL, height: Theme.Size.wellL)
                    .background(Theme.danger, in: .circle)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .contentShape(.circle)
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Hang Up")
            .accessibilityIdentifier("voice-dialing-hang-up")
        }
        .padding(.horizontal, Theme.Space.xs)
        .padding(.vertical, Theme.Space.xs)
        .modifier(ComposerSurface(glass: true))
        .shellScaled()
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("voice-dialing")
    }
}

/// The new-conversation page's side of voice: asks the group's hub about voice while the app is in front (as a
/// conversation's composer does, `ComposerVoice`), and says why a call from the page could not go ahead.
struct VoiceStarterSupport: View {
    let group: String
    let active: Bool
    @Environment(AppModel.self) private var model

    var body: some View {
        let dialer = StarterDialer.shared
        Color.clear
            .allowsHitTesting(false)
            .accessibilityHidden(true)
            .tabActiveTask(id: VoiceProbeID(group: group, active: active)) {
                guard active, VoicePlatform.current == .phone, let api = model.api(group) else { return }
                await VoiceSupport.shared.refresh(group: group, api: api)
            }
            .voiceUnavailableAlert(Binding(get: { dialer.notes[group] }, set: { dialer.notes[group] = $0 }), model: model)
    }
}

extension ConversationVoiceState {
    func offersStarterCall(group: String) -> Bool {
        #if os(iOS)
        VoiceSupport.shared.availability(for: nil, group: group, opens: true).isAvailable
        #else
        false // Apple Vision Pro's new conversation has the input line, with no phone icon
        #endif
    }

    func starterIconLabel(group: String) -> String {
        #if os(iOS)
        if PersonaCalls.shared.ownerCall?.phase.isLive == true { return String(localized: "Show Call") }
        if VoiceEntry.placesSystemCall { return String(localized: "Call \(AppModel.shared.assistantShownName)") }
        #endif
        return String(localized: "Start Voice Chat")
    }

    func startFromStarter(_ call: StarterCall) {
        #if os(iOS)
        let calls = PersonaCalls.shared
        // The iPhone: a system call that opens its conversation; its screen says "Calling…" at once, and refuses there
        // (an urgent call, a recording, the hub's side, the microphone, a start that failed). A call already on shows.
        if VoiceEntry.placesSystemCall {
            Haptics.tap()
            Task { await calls.callOpening(call) }
            return
        }
        let dialer = StarterDialer.shared
        if calls.urgentInProgress {
            dialer.notes[call.group] = PersonaCalls.urgentNote
            return
        }
        // The voice chat in the app: one already on (a call to Persona, or a voice chat in a conversation) is ended from
        // its own page, not replaced from here.
        if let name = calls.liveOwnerCallName ?? liveVoiceChatName {
            dialer.notes[call.group] = .systemCallOn(name)
            return
        }
        Haptics.tap()
        Task { await dialer.call(call) }
        #endif
    }

    func starterDialing(group: String) -> AnyView? {
        #if os(iOS)
        guard let phase = StarterDialer.shared.dialing[group] else { return nil }
        return AnyView(VoiceDialingBar(phase: phase, name: AppModel.shared.assistantShownName) { StarterDialer.shared.cancel(group: group) })
        #else
        return nil
        #endif
    }

    func starterSupport(group: String, active: Bool) -> AnyView {
        AnyView(VoiceStarterSupport(group: group, active: active))
    }

    /// The voice chat in the app that is on, as its page names it; nil when none is.
    private var liveVoiceChatName: String? {
        guard let chat = VoiceCalls.shared.current, !chat.phase.isEnded else { return nil }
        return VoiceEntry.callTitle(chat.key, model: AppModel.shared)
    }
}
