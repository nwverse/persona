#if os(iOS)
import PersonaWire
import SwiftUI

// The hub's speech setup on the Meetings page (#23457, docs/extensions/volcengine-speech.md "Recommending it"): while
// the hub can't transcribe meetings and recommends a speech service, the transcription line under Record ends in a link
// that opens its steps; the steps' button asks for the key right there and sends it, and the hub turns the service on,
// checks and saves the key and uses it for meetings in that one call. Whether there is an offer, its words, its steps
// and what the button does all come from the hub (GET /api/v1/extensions/-/speech-setup); a hub without it offers none.

/// What the hub offers meetings now, read as the Meetings page opens.
@MainActor @Observable
final class MeetingSpeechSetup {
    static let shared = MeetingSpeechSetup()

    /// The offer while the hub can't transcribe meetings; nil when it can, when it has nothing to offer, and on a hub
    /// older than the offer.
    private(set) var offer: SpeechSetupOffer?
    /// Counts setups done here: the page reads the hub's transcription settings again after one.
    private(set) var setups = 0

    func refresh(api: APIClient) async {
        do {
            let answer: SpeechSetup = try await api.get("/api/v1/extensions/-/speech-setup")
            take(answer)
        } catch {
            if !Task.isCancelled { offer = nil }
        }
    }

    /// The offer's button: the key when it asks for one. Throws the hub's words (a refused key) as an `APIError`.
    func setUp(api: APIClient, key: String?) async throws {
        let answer: SpeechSetup = try await api.post("/api/v1/extensions/-/speech-setup/meetings", body: SetUp(key: key))
        take(answer)
        setups += 1
    }

    private func take(_ answer: SpeechSetup) {
        offer = answer.meetings.ready ? nil : answer.meetings.offer
    }

    private nonisolated struct SetUp: Encodable {
        var key: String?
    }
}

/// The offer's steps, as a sheet over the Meetings page: the service, why, each step with its console page, and one
/// button. With a key to ask for, the button first shows the key field and the hub's note on where meeting audio goes.
struct MeetingSpeechSetupSheet: View {
    var offer: SpeechSetupOffer
    var done: () -> Void
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @Environment(\.openURL) private var openURL
    @State private var asking = false
    @State private var key = ""
    @State private var busy = false
    @State private var failure: String?

    private var asksKey: Bool { offer.asksKey == true }

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: Theme.Space.l) {
                    heading
                    if !offer.steps.isEmpty { steps }
                    if asking { keyEntry }
                    if !asksKey, let note = offer.note { noteText(note) }
                }
                .padding(.horizontal, Theme.Space.page)
                .padding(.vertical, Theme.Space.l)
                .frame(maxWidth: Theme.Size.readable, alignment: .leading)
                .frame(maxWidth: .infinity)
            }
            .scrollDismissesKeyboard(.interactively)
            .themedGroupedPage()
            .safeAreaInset(edge: .bottom, spacing: 0) { footer }
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button { dismiss() } label: { ThemedIcon(Theme.Icon.close) }
                        .accessibilityLabel(Text("Close"))
                        .disabled(busy)
                }
            }
        }
        .presentationDetents([.large])
        .presentationDragIndicator(.visible)
        .interactiveDismissDisabled(busy)
        #if DEBUG
        .onAppear { if UserDefaults.standard.string(forKey: "openSpeechSetup") == "key", asksKey { asking = true } }
        #endif
        .accessibilityIdentifier("meeting-speech-setup")
    }

    private var heading: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            IconTile(Theme.Icon.meetingTranscription, tint: Theme.accent)
                .accessibilityHidden(true)
            Text(offer.title).font(Theme.Font.title)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityAddTraits(.isHeader)
            Text(offer.summary).font(Theme.Font.secondary).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    private var steps: some View {
        VStack(alignment: .leading, spacing: Theme.Space.flush) {
            ForEach(Array(offer.steps.enumerated()), id: \.offset) { i, step in
                if i > 0 { Divider().padding(.leading, Theme.Size.icon + Theme.Space.m) }
                stepRow(i + 1, step)
            }
        }
        .card()
    }

    private func stepRow(_ n: Int, _ step: SpeechSetupStep) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.m) {
            Text(n, format: .number).font(Theme.Font.captionStrong).monospacedDigit().foregroundStyle(Theme.accent)
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                .background(Theme.accentTint, in: .circle)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(step.title).font(Theme.Font.bodyStrong)
                if let description = step.description {
                    Text(description).font(Theme.Font.secondary).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if let raw = step.url, let url = URL(string: raw), url.scheme == "https" {
                    Button { openURL(url) } label: {
                        Label { Text(step.linkLabel ?? raw).lineLimit(1) } icon: { ThemedIcon(Theme.Icon.openExternal) }
                            .font(Theme.Font.secondaryStrong)
                    }
                    .buttonStyle(.borderless)
                    .padding(.top, Theme.Space.xxs)
                    .accessibilityIdentifier("meeting-speech-setup-link")
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(.vertical, Theme.Space.m)
        .accessibilityElement(children: .contain)
    }

    private var keyEntry: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text(offer.keyTitle ?? offer.name).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
            SecretField(String(localized: "Paste the API key"), text: $key, identifier: "meeting-speech-setup-key")
                .onSubmit { save() }
                .padding(.horizontal, Theme.Space.m)
                .scaledFrame(minHeight: Theme.Size.tapTarget)
                .card(padding: Theme.Space.flush)
                .disabled(busy)
            if let failure {
                Label { Text(failure).fixedSize(horizontal: false, vertical: true) } icon: { ThemedIcon(Theme.Icon.error) }
                    .font(Theme.Font.caption).foregroundStyle(Theme.danger)
                    .accessibilityIdentifier("meeting-speech-setup-failure")
            }
            if let note = offer.note { noteText(note) }
        }
    }

    private func noteText(_ note: String) -> some View {
        Text(note).font(Theme.Font.caption).foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
    }

    private var footer: some View {
        Button { asksKey && !asking ? ask() : save() } label: {
            HStack(spacing: Theme.Space.s) {
                Text(asking ? String(localized: "Save") : offer.action).lineLimit(1)
                if busy { ProgressView() }
            }
            .font(Theme.Font.heading)
            .foregroundStyle(Theme.onSolid)
            .scaledFrame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
        }
        .themedButton(prominent: true)
        .disabled(busy || asking && key.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.s)
        .background { Theme.groupedPage.ignoresSafeArea(edges: .bottom) }
        .accessibilityIdentifier("meeting-speech-setup-action")
    }

    private func ask() {
        Haptics.tap()
        withAnimation(Theme.Motion.standard) { asking = true }
    }

    private func save() {
        let typed = key.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !busy, let api = model.api, !(asksKey && typed.isEmpty) else { return }
        busy = true
        failure = nil
        Task {
            do {
                try await MeetingSpeechSetup.shared.setUp(api: api, key: asksKey ? typed : nil)
                key = ""
                Haptics.success()
                done()
                dismiss()
            } catch {
                Haptics.error()
                failure = (error as? APIError)?.message ?? error.localizedDescription
            }
            busy = false
        }
    }
}
#endif
