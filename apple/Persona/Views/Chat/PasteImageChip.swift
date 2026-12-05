import SwiftUI
import UIKit

/// Whether the clipboard holds unconsumed content the composer can offer inline: queried solely with prompt-free
/// metadata (`hasImages`, `hasStrings`, `hasURLs`, `changeCount`) off the main actor so iOS never shows an "Allow
/// Paste" alert passively. A copy made while the app is in the background is seen when it comes back.
@MainActor @Observable final class PasteboardImages {
    nonisolated enum Offer: Equatable, Sendable {
        case image
        case text
    }

    nonisolated struct Snapshot: Sendable {
        var hasImages: Bool
        var hasText: Bool = false
        var changeCount: Int?
        var retry = false

        var offer: Offer? {
            if hasImages { return .image }
            if hasText { return .text }
            return nil
        }
    }
    typealias Reader = @Sendable () -> Snapshot
    typealias ChangeCountReader = @Sendable () -> Int

    static let shared = PasteboardImages(center: .default, read: PasteboardImages.readSnapshot)

    private(set) var offer: Offer?
    var offered: Bool { offer != nil }
    /// The clipboard's `changeCount` taken or dismissed: the same copy is offered once.
    @ObservationIgnored private var handled = -1
    /// The copy which produced the current offer.
    private(set) var offerCount: Int?
    @ObservationIgnored private var observers: [NSObjectProtocol] = []
    @ObservationIgnored private let reader: Reader
    @ObservationIgnored private let changeCountReader: ChangeCountReader
    /// One read at a time. A notification while it runs requests exactly one trailing read.
    @ObservationIgnored private var readTask: Task<Void, Never>?
    @ObservationIgnored private var dirty = false

    init(center: NotificationCenter, read: @escaping Reader,
         changeCount: @escaping ChangeCountReader = { UIPasteboard.general.changeCount }) {
        reader = read
        changeCountReader = changeCount
        for name in [UIPasteboard.changedNotification, UIApplication.didBecomeActiveNotification] {
            observers.append(center.addObserver(forName: name, object: nil, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.refresh() }
            })
        }
        refresh()
    }

    func refresh() {
        if readTask != nil {
            dirty = true
            return
        }
        startRead()
    }

    /// Marks the clipboard's current copy as handled on an explicit paste action so a delayed observer read cannot
    /// consume a newer copy that arrived afterwards.
    func take() {
        handled = changeCountReader()
        offer = nil
        offerCount = nil
        refresh()
    }

    /// Dismisses a specific presented offer without consuming a newer copy that arrived before the action ran.
    func dismiss(_ presentedCount: Int? = nil) {
        guard let presentedCount = presentedCount ?? offerCount, presentedCount == offerCount else { return }
        handled = presentedCount
        offer = nil
        offerCount = nil
        refresh()
    }

    #if DEBUG
    /// Tests await the current read and any trailing read requested while it was in flight.
    func idle() async {
        while let readTask { await readTask.value }
    }
    #endif

    /// Reads clipboard text (or URL string) off the main actor after an explicit tap on the inline paste prompt.
    nonisolated static func readText() -> String? {
        let board = UIPasteboard.general
        if let text = board.string, !text.isEmpty { return text }
        if let url = board.url { return url.absoluteString }
        return nil
    }

    /// Reads up to `limit` clipboard images off the main actor after an explicit tap on the inline paste prompt.
    nonisolated static func readImages(limit: Int) -> [UIImage] {
        let board = UIPasteboard.general
        if let images = board.images, !images.isEmpty {
            return Array(images.prefix(limit))
        }
        if let image = board.image {
            return [image]
        }
        return []
    }

    private func startRead() {
        dirty = false
        let reader = reader
        readTask = Task { @MainActor [weak self] in
            let snapshot = await Task.detached { reader() }.value
            self?.finishRead(snapshot)
        }
    }

    private func finishRead(_ snapshot: Snapshot) {
        readTask = nil
        if snapshot.retry || dirty {
            startRead()
            return
        }
        if let kind = snapshot.offer, let changeCount = snapshot.changeCount, changeCount != handled {
            offer = kind
            offerCount = changeCount
        } else {
            offer = nil
            offerCount = nil
        }
    }

    nonisolated static func readSnapshot() -> Snapshot {
        let board = UIPasteboard.general
        // A single count before and after metadata calls keeps a concurrent replacement from becoming a stale offer.
        // Only prompt-free metadata is queried here; content is never read until the user taps the prompt.
        for _ in 0..<3 {
            let before = board.changeCount
            let hasImages = board.hasImages
            let hasText = !hasImages && (board.hasStrings || board.hasURLs)
            let after = board.changeCount
            if before == after {
                let hasOffer = hasImages || hasText
                return Snapshot(hasImages: hasImages, hasText: hasText, changeCount: hasOffer ? after : nil)
            }
        }
        return Snapshot(hasImages: false, hasText: false, changeCount: nil, retry: true)
    }
}

/// Inline placeholder for an empty composer text field: draws the ordinary placeholder normally, and while the field
/// is focused with unconsumed clipboard content replaces it with a single-line muted prompt that pastes on tap and
/// disappears the moment typing starts.
struct ComposerPastePlaceholder: View {
    var placeholder: String
    var focused: Bool
    var pasteText: (String) -> Void
    var pasteImage: ((UIImage) -> Void)?
    @State private var board = PasteboardImages.shared

    private var activeOffer: PasteboardImages.Offer? {
        guard focused, let offer = board.offer else { return nil }
        if offer == .image, pasteImage == nil { return nil }
        return offer
    }

    var body: some View {
        if let offer = activeOffer {
            Button {
                paste(offer)
            } label: {
                promptLabel(offer)
                    .tapTargetHeight(alignment: .leading)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier(offer == .image ? "composer-paste-image" : "composer-paste-text")
        } else {
            Text(placeholder)
                .font(Theme.Font.body)
                .foregroundStyle(.tertiary)
                .lineLimit(1)
                .minimumScaleFactor(0.5)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
        }
    }

    @ViewBuilder private func promptLabel(_ offer: PasteboardImages.Offer) -> some View {
        switch offer {
        case .text:
            Text("Tap to paste clipboard")
                .font(Theme.Font.body)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .truncationMode(.tail)
                .minimumScaleFactor(0.75)
        case .image:
            HStack(spacing: Theme.Space.sm) {
                ThemedIcon(Theme.Icon.photo)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.iconS, height: Theme.Size.iconS)
                    .background(Theme.Fill.chip, in: .rect(cornerRadius: Theme.Radius.badge, style: .continuous))
                    .accessibilityHidden(true)
                Text("Tap to paste image")
                    .font(Theme.Font.body)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .minimumScaleFactor(0.75)
            }
            .padding(.leading, Theme.Space.xxs)
        }
    }

    private func paste(_ offer: PasteboardImages.Offer) {
        Haptics.tap()
        board.take()
        switch offer {
        case .text:
            Task { @MainActor in
                if let pasted = await Task.detached(operation: PasteboardImages.readText).value {
                    pasteText(pasted)
                }
            }
        case .image:
            guard let pasteImage else { return }
            let limit = ImageLimits.standard.perMessage + FileAttachments.most
            Task { @MainActor in
                let images = await Task.detached { PasteboardImages.readImages(limit: limit) }.value
                for img in images { pasteImage(img) }
            }
        }
    }
}
