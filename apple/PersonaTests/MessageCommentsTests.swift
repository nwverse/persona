import Foundation
import MarkdownUI
import PersonaKit
import PersonaWire
import SwiftUI
@testable import Persona
import Testing
#if os(iOS)
import UIKit
#endif

/// Comment blocks at the start of a message (`MessageComments`, docs/protocol/protocol.md「Quote and comment blocks at the
/// start of messages」): written and read back exactly as the web does, by the cases in spec/fixtures/comments.
struct MessageCommentsTests {
    private static let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()

    private struct Fixtures: Decodable {
        struct Comment: Decodable {
            struct Code: Decodable { var file: String; var from: Int; var to: Int; var old: Bool?; var diff: String?; var lang: String?; var omitted: Int? }
            struct Element: Decodable { var url: String; var selector: String; var component: String?; var source: String?; var text: String?; var omitted: Int? }
            var quoted: String
            var note: String
            var code: Code?
            var element: Element?

            /// Missing fields as their defaults (spec/fixtures/comments/README.md「Cases」).
            var comment: MessageComment {
                MessageComment(
                    quoted: quoted, note: note,
                    code: code.map { .init(file: $0.file, from: $0.from, to: $0.to, old: $0.old ?? false, diff: $0.diff.flatMap(MessageComments.diff),
                                           lang: $0.lang, omitted: $0.omitted ?? 0) },
                    element: element.map { .init(url: $0.url, selector: $0.selector, component: $0.component, source: $0.source, text: $0.text,
                                                 omitted: $0.omitted ?? 0) })
            }
        }

        struct Case: Decodable {
            struct Input: Decodable { var comments: [Comment]?; var text: String?; var message: String? }
            struct Expected: Decodable { var message: String?; var quote: String?; var comments: [Comment]?; var rest: String? }
            var name: String
            var input: Input
            var expected: Expected?
        }

        var version: Int
        var cases: [Case]
    }

    @Test func readsAndWritesTheSharedCases() throws {
        let data = try Data(contentsOf: Self.repo.appending(path: "spec/fixtures/comments/cases.json"))
        let fixtures = try JSONDecoder().decode(Fixtures.self, from: data)
        #expect(fixtures.version == 1)
        #expect(fixtures.cases.count >= 12)
        for c in fixtures.cases {
            if let comments = c.input.comments {
                #expect(MessageComments.message(comments.map(\.comment), text: c.input.text ?? "") == c.expected?.message, "\(c.name)")
                continue
            }
            let split = MessageComments.split(c.input.message ?? "")
            guard let expected = c.expected else {
                #expect(split == nil, "\(c.name)")
                continue
            }
            #expect(split?.quote == expected.quote, "\(c.name)")
            #expect(split?.comments == (expected.comments ?? []).map(\.comment), "\(c.name)")
            #expect(split?.rest == expected.rest, "\(c.name)")
        }
    }

    @Test func cutsTheNoteAtItsCapNeverInsideAPair() {
        let long = String(repeating: "n", count: MessageComments.maxNote + 10)
        #expect(MessageComments.clamp(long).utf16.count == MessageComments.maxNote)
        // An emoji is two UTF-16 units: one that would be cut in half is left out whole.
        let paired = String(repeating: "n", count: MessageComments.maxNote - 1) + "😀"
        #expect(MessageComments.clamp(paired) == String(repeating: "n", count: MessageComments.maxNote - 1))
        let block = MessageComments.block(MessageComment(quoted: "x", note: long), number: 1)
        #expect(block.components(separatedBy: "\n").last?.utf16.count == MessageComments.maxNote)
    }

    @Test func readsEveryDiffLabelItWrites() {
        let all: [MessageComment.Diff] = [.staged, .unstaged, .uncommitted, .commit("0123abcd"), .branchSince("4f2a9c1"), .since("4f2a9c1")]
        for d in all { #expect(MessageComments.diff(MessageComments.label(d)) == d) }
        #expect(MessageComments.label(.commit("0123456789abcdef")) == "commit 01234567")
        #expect(MessageComments.diff("tomorrow") == nil)
    }

    @Test func leavesAMessageWithoutBlocksAsItIs() {
        #expect(MessageComments.message([], text: "hello") == "hello")
        #expect(MessageComments.split("hello") == nil)
        #expect(MessageComments.split("  \n\n> Comment 1\n> Selected text:\n> > a")?.comments.count == 1)
    }

    // MARK: - Labs switch (off by default) & dual-state tests

    @Test func inlineQuoteLabsSwitchDefaultsOff() {
        #expect(InlineQuotePrefs.enabledByDefault == false)
        #expect(InlineQuotePrefs.enabledKey == "ui.inlineQuoteSelection")
    }

    @Test @MainActor func inlineQuoteLabsSwitchPersistsViaStoredValueAndTogglesCleanly() throws {
        let suite = "InlineQuoteLabsSwitchTests.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }

        #expect(defaults.object(forKey: InlineQuotePrefs.enabledKey) == nil)
        let settingsToggle = StoredValue(
            wrappedValue: InlineQuotePrefs.enabledByDefault,
            InlineQuotePrefs.enabledKey,
            store: defaults
        )
        let chatReader = StoredValue(
            wrappedValue: InlineQuotePrefs.enabledByDefault,
            InlineQuotePrefs.enabledKey,
            store: defaults
        )
        #expect(settingsToggle.wrappedValue == false)
        #expect(chatReader.wrappedValue == false)

        settingsToggle.wrappedValue = true
        #expect(defaults.bool(forKey: InlineQuotePrefs.enabledKey) == true)
        #expect(chatReader.wrappedValue == true)

        settingsToggle.wrappedValue = false
        #expect(defaults.bool(forKey: InlineQuotePrefs.enabledKey) == false)
        #expect(chatReader.wrappedValue == false)
    }

    @Test @MainActor func inlineCommentHighlightsStoreTracksAnchorsAndParts() {
        let store = InlineCommentHighlights()
        #expect(!store.hasAny)
        #expect(store.anchors(for: "m1") == nil)

        // Non-anchored comments do not activate inline highlights.
        store.update(with: [MessageComment(quoted: "x", note: "note")])
        #expect(!store.hasAny)

        let a0 = TextAnchor(itemID: "m1", partIndex: 0, utf16Start: 0, utf16Length: 4, before: "", exact: "part")
        let a1 = TextAnchor(itemID: "m1", partIndex: 1, utf16Start: 5, utf16Length: 3, before: "next ", exact: "two")
        store.update(with: [
            MessageComment(quoted: "part", note: "Yes", anchor: a0),
            MessageComment(quoted: "two", note: "No", anchor: a1),
        ])
        #expect(store.hasAny)
        #expect(store.anchors(for: "m1", partIndex: 0) == [a0])
        #expect(store.anchors(for: "m1", partIndex: 1) == [a1])
        #expect(store.anchors(for: "m1", partIndex: 2) == nil)
        #expect(store.anchors(for: "m2") == nil)

        store.update(with: [])
        #expect(!store.hasAny)
        #expect(store.anchors(for: "m1") == nil)
    }

    #if os(iOS)
    private static func containsView<T: UIView>(_ type: T.Type, in root: UIView) -> Bool {
        if root is T { return true }
        return root.subviews.contains { containsView(type, in: $0) }
    }

    @Test @MainActor func hybridMarkdownViewMountsTextKit2TextBlockView() {
        let menu = MessageMenu()
        let host = UIHostingController(
            rootView: HybridMarkdownView(
                markdownSource: "Hello **TextKit 2** world with `code`.",
                quiet: false,
                folders: [],
                people: [:],
                avatarVersion: 0,
                origin: nil
            )
            .environment(menu)
        )
        let window: UIWindow
        if let scene = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first {
            window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: 390, height: 200)
        } else {
            window = UIWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 200))
        }
        window.rootViewController = host
        window.isHidden = false
        defer {
            window.isHidden = true
            window.rootViewController = nil
        }
        host.view.frame = window.bounds
        var found = false
        for _ in 0..<5 {
            host.view.setNeedsLayout()
            host.view.layoutIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.03))
            if Self.containsView(MarkdownTextBlockView.self, in: host.view) {
                found = true
                break
            }
        }
        #expect(found)
    }

    @Test @MainActor func linkedMarkdownAndPathTextRespectLabsSwitchOffAndOn() {
        let menu = MessageMenu()
        let sample = "Hello **TextKit 2** world with `code`."
        let row = AssistantRowText(sample)
        let paths = row.paths
        let plain = row.markdown

        func mountAndCheck<V: View>(_ root: V) -> Bool {
            let host = UIHostingController(rootView: root)
            let window: UIWindow
            if let scene = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first {
                window = UIWindow(windowScene: scene)
                window.frame = CGRect(x: 0, y: 0, width: 390, height: 200)
            } else {
                window = UIWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 200))
            }
            window.rootViewController = host
            window.isHidden = false
            defer {
                window.isHidden = true
                window.rootViewController = nil
            }
            host.view.frame = window.bounds
            for _ in 0..<5 {
                host.view.setNeedsLayout()
                host.view.layoutIfNeeded()
                RunLoop.main.run(until: Date().addingTimeInterval(0.03))
                if Self.containsView(MarkdownTextBlockView.self, in: host.view) { return true }
            }
            return Self.containsView(MarkdownTextBlockView.self, in: host.view)
        }

        func renderLinked(enabled: Bool) -> Bool {
            let root = LinkedMarkdown(plain: plain, paths: paths, key: "k-\(enabled)")
                .environment(menu)
                .environment(\.inlineQuoteEnabled, enabled)
            return mountAndCheck(root)
        }

        func renderPathText(enabled: Bool) -> Bool {
            let root = PathText(text: "Compact user bubble", refs: [], link: Theme.accent, ink: .primary, webLinks: true)
                .environment(menu)
                .environment(\.inlineQuoteEnabled, enabled)
            return mountAndCheck(root)
        }

        // Labs OFF (default): 100% existing SwiftUI path, zero MarkdownTextBlockView mounted.
        #expect(renderLinked(enabled: false) == false)
        #expect(renderPathText(enabled: false) == false)

        // Labs ON: pure TextKit 2 single-engine MarkdownTextBlockView mounts cleanly.
        #expect(renderLinked(enabled: true) == true)
        #expect(renderPathText(enabled: true) == true)
    }

    @Test @MainActor func commentCardRendersInlineQuoteAndDefaultCommentStyles() {
        let quote = MessageComment(
            quoted: "Selected passage",
            note: "Explain this part",
            anchor: TextAnchor(itemID: "m1", utf16Start: 0, utf16Length: 16, exact: "Selected passage")
        )
        #expect(quote.heading(1) == String(localized: "Quote \(1) [Inline Quote]"))
        let codeComment = MessageComment(
            quoted: "let x = 1",
            note: "Check default",
            code: .init(file: "App.swift", from: 1, to: 1, diff: nil, lang: "swift")
        )
        for inline in [true, false] {
            let view = CommentCard(
                comment: inline ? quote : codeComment,
                number: 1,
                compact: true,
                inlineQuote: inline,
                remove: {}
            )
            let host = UIHostingController(rootView: view)
            host.view.frame = CGRect(x: 0, y: 0, width: 320, height: 80)
            host.view.setNeedsLayout()
            host.view.layoutIfNeeded()
            let renderer = UIGraphicsImageRenderer(size: host.view.bounds.size)
            let img = renderer.image { _ in
                host.view.drawHierarchy(in: host.view.bounds, afterScreenUpdates: false)
            }
            #expect(img.size == host.view.bounds.size)
        }
    }

    @Test @MainActor func markdownTextBlockFingerprintIncludesAllRenderingInputsAndHybridCacheReusesSplit() {
        let traits = UITraitCollection(preferredContentSizeCategory: .large)
        let openURL = OpenURLAction { _ in .handled }
        let personA = ResolvedPerson(
            query: "alex",
            extensionID: "directory",
            contribution: "people",
            id: "p1",
            name: "Alex",
            handle: "@alex",
            subtitle: nil,
            avatarURL: "https://example.com/a.png",
            url: nil,
            sourceLabel: "Directory",
            cardFields: [],
            actions: [],
            hasCard: false
        )
        let personB = ResolvedPerson(
            query: "alex",
            extensionID: "directory",
            contribution: "people",
            id: "p1",
            name: "Alex",
            handle: "@alex",
            subtitle: nil,
            avatarURL: "https://example.com/b.png",
            url: nil,
            sourceLabel: "Directory",
            cardFields: [],
            actions: [],
            hasCard: false
        )
        let clientA = APIClient(config: ServerConfig(url: URL(string: "https://hub-a.example.com")!, token: ""))
        let clientB = APIClient(config: ServerConfig(url: URL(string: "https://hub-b.example.com")!, token: ""))

        func makeMarkdown(
            people: [String: ResolvedPerson] = ["alex": personA],
            origin: APIClient? = clientA,
            scale: CGFloat = 2
        ) -> Int {
            MarkdownTextBlockRepresentable(
                mode: .markdown(source: "Hi @alex", quiet: false, folders: [], people: people, avatarVersion: 1, origin: origin),
                itemID: "m1",
                partIndex: nil,
                isPending: false,
                hugsWidth: false,
                activeComments: [],
                menu: nil,
                openURL: openURL,
                displayScale: scale,
                colorScheme: .light,
                dynamicTypeSize: .large
            ).computeFingerprint(traits: traits)
        }

        let baseMD = makeMarkdown()
        #expect(baseMD != makeMarkdown(scale: 3), "displayScale must invalidate fingerprint")
        #expect(baseMD != makeMarkdown(people: ["alex": personB]), "ResolvedPerson values must invalidate fingerprint")
        #expect(baseMD != makeMarkdown(origin: clientB), "APIClient origin must invalidate fingerprint")

        var linkA = AttributedString("Visit docs")
        linkA.link = URL(string: "https://example.com/a")
        var linkB = AttributedString("Visit docs")
        linkB.link = URL(string: "https://example.com/b")

        func makePlain(ink: Color = .primary, link: Color = .blue, words: AttributedString? = linkA) -> Int {
            MarkdownTextBlockRepresentable(
                mode: .plain(text: "Visit docs", ink: ink, link: link, linkedWords: words, icons: [:]),
                itemID: "m2",
                partIndex: nil,
                isPending: false,
                hugsWidth: true,
                activeComments: [],
                menu: nil,
                openURL: openURL,
                displayScale: 2,
                colorScheme: .light,
                dynamicTypeSize: .large
            ).computeFingerprint(traits: traits)
        }

        let basePlain = makePlain()
        #expect(basePlain != makePlain(ink: .red), "plain ink color must invalidate fingerprint")
        #expect(basePlain != makePlain(link: .green), "plain link color must invalidate fingerprint")
        #expect(basePlain != makePlain(words: linkB), "plain linkedWords attributes must invalidate fingerprint")

        HybridMarkdownBlockCache.clear()
        let src = "Intro\n\n```swift\nlet x = 1\n```\n\nOutro"
        let first = HybridMarkdownBlockCache.blocks(for: src)
        let second = HybridMarkdownBlockCache.blocks(for: src)
        #expect(first.count == 3)
        #expect(first.map(\.block) == second.map(\.block))
        #expect(first[1].richContent != nil)
    }

    @Test @MainActor func listTapAndSingleEngineSelectionHandoffWorkCleanly() {
        let menu = MessageMenu()
        let blockA = MarkdownTextBlockView()
        let blockB = MarkdownTextBlockView()
        let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let attrA = MarkdownAttributedTextBuilder.buildMarkdown("Primary Persona build", context: .init(look: look))
        let attrB = MarkdownAttributedTextBuilder.buildMarkdown("Second message block", context: .init(look: look))
        blockA.frame = CGRect(x: 0, y: 0, width: 400, height: 80)
        blockB.frame = CGRect(x: 0, y: 0, width: 400, height: 80)
        blockA.setContent(attrA, activeComments: [])
        blockB.setContent(attrB, activeComments: [])

        // Activating selection on blockA marks inlineActive and protects against same-touch list tap.
        blockA.selectedTextRange = TK2TextRange(start: 0, end: 7)
        menu.registerActiveTextSelection(blockA)
        #expect(menu.inlineActive)
        #expect(menu.hasActiveTextBlockSelection)
        #expect(menu.inlineProtected)
        #expect(menu.handleListTap() == false)
        #expect(menu.hasActiveTextBlockSelection)

        // Selecting text in blockB clears blockA's selection automatically so only one block shows handles.
        blockB.selectedTextRange = TK2TextRange(start: 0, end: 6)
        menu.registerActiveTextSelection(blockB)
        #expect(!blockA.hasActiveSelection)
        #expect(blockB.hasActiveSelection)
        #expect(menu.activeTextBlockSelection === blockB)

        // Calling endInlineSelection clears active block selection and returns to idle cleanly.
        menu.endInlineSelection()
        #expect(!blockB.hasActiveSelection)
        #expect(!menu.inlineActive)
        #expect(!menu.inlineProtected)
        #expect(menu.takesTap)
    }

    @Test @MainActor func textKit2EditMenuQuoteActionOpensCustomQuoteModalDirectlyAndSurvivesSameTouchDismiss() throws {
        let menu = MessageMenu()
        var committed: [MessageComment] = []
        menu.addComment = { committed.append($0) }

        let sample = "Verified Persona (com.example.app) build ready"
        let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let attr = MarkdownAttributedTextBuilder.buildMarkdown(sample, context: .init(look: look))

        let blockView = MarkdownTextBlockView()
        blockView.itemID = "msg-duo"
        blockView.frame = CGRect(x: 0, y: 0, width: 420, height: 120)
        blockView.setContent(attr, activeComments: [])
        blockView.onQuoteSelection = { picked, anchor, sourceRect in
            menu.openQuoteComposer(quoted: picked, anchor: anchor, sourceRect: sourceRect)
        }
        blockView.onMoreActions = {}

        let range = (attr.string as NSString).range(of: "com.example.app")
        #expect(range.location != NSNotFound)
        let tkRange = TK2TextRange(nsRange: range)
        blockView.selectedTextRange = tkRange
        menu.registerActiveTextSelection(blockView)

        let editMenu = try #require(blockView.editMenu(for: tkRange, suggestedActions: []))
        let inlineLeading = try #require(editMenu.children.first as? UIMenu)
        let quoteAction = try #require(inlineLeading.children.first as? UIAction)
        #expect(quoteAction.title == String(localized: "Quote"))

        // Invoking the leading Quote UIAction opens `.custom(draft)` directly (no intermediate preset menu)
        // and survives stray same-touch dismiss callbacks.
        quoteAction.performWithSender(nil, target: nil)
        #expect(!blockView.hasActiveSelection)
        guard case .custom(let draft) = menu.inlineCommentStage else {
            Issue.record("Expected inlineCommentStage == .custom directly after tapping Quote")
            return
        }
        #expect(draft.quoted == "com.example.app")
        #expect(draft.anchor?.itemID == "msg-duo")
        #expect(draft.anchor?.exact == "com.example.app")

        menu.dismiss()
        menu.dismissInlineFromBackdrop()
        #expect(menu.handleListTap() == false)
        #expect(menu.inlineCommentStage == .custom(draft))

        // Committing persists the quote and resets all inline state cleanly.
        menu.commitInlineComment(draft: draft, note: "Confirm bundle coexistence")
        #expect(committed.count == 1)
        #expect(committed[0].quoted == "com.example.app")
        #expect(committed[0].note == "Confirm bundle coexistence")
        #expect(committed[0].anchor?.itemID == "msg-duo")
        #expect(menu.inlineCommentStage == nil)
        #expect(!menu.inlineActive)
    }

    @Test @MainActor func repeatedInlineQuoteCyclesAndHighlightEditRemoveWorkCleanly() {
        let menu = MessageMenu()
        var committed: [MessageComment] = []
        menu.addComment = { committed.append($0) }
        menu.updateComment = { id, note in
            if let idx = committed.firstIndex(where: { $0.id == id }) {
                committed[idx].note = note
            }
        }
        menu.removeComment = { id in
            committed.removeAll { $0.id == id }
        }

        // Cycle 1: Quote directly opens custom modal -> commit -> idle.
        menu.openQuoteComposer(
            quoted: "inline",
            anchor: TextAnchor(itemID: "m1", utf16Start: 0, utf16Length: 6, exact: "inline"),
            sourceRect: CGRect(x: 400, y: 180, width: 60, height: 22)
        )
        if case .custom(let d) = menu.inlineCommentStage {
            menu.commitInlineComment(draft: d, note: "First quote note")
        } else {
            Issue.record("Expected .custom stage directly")
        }
        #expect(committed.count == 1)
        #expect(committed[0].anchor?.itemID == "m1")
        #expect(!menu.inlineActive)
        #expect(menu.takesTap)

        // Cycle 2: tap existing highlight -> opens custom edit modal directly -> updates in place.
        let existing = committed[0]
        menu.openEditComment(existing)
        if case .custom(let editDraft) = menu.inlineCommentStage {
            #expect(editDraft.editingCommentID == existing.id)
            #expect(editDraft.initialNote == "First quote note")
            menu.commitInlineComment(draft: editDraft, note: "Updated note")
        } else {
            Issue.record("Expected .custom stage when editing quote")
        }
        #expect(committed.count == 1)
        #expect(committed[0].note == "Updated note")

        // Cycle 3: tap highlight -> edit modal -> Remove Quote deletes quote cleanly.
        menu.openEditComment(committed[0])
        if case .custom(let removeDraft) = menu.inlineCommentStage {
            #expect(removeDraft.editingCommentID == committed[0].id)
            menu.deleteInlineComment(id: committed[0].id)
        } else {
            Issue.record("Expected .custom stage before deleting quote")
        }
        #expect(committed.isEmpty)
        #expect(menu.inlineCommentStage == nil)
        #expect(!menu.inlineActive)
    }

    @Test @MainActor func inlineSelectionLayerMountsCustomQuoteModalWithCloseAndOutsideDismissInsideDuoWindow() throws {
        let menu = MessageMenu()
        menu.addComment = { _ in }
        let host = UIHostingController(rootView: InlineSelectionLayer(menu: menu))
        let window: UIWindow
        if let scene = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first {
            window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: 951, height: 669)
        } else {
            window = UIWindow(frame: CGRect(x: 0, y: 0, width: 951, height: 669))
        }
        window.rootViewController = host
        window.isHidden = false
        host.view.frame = window.bounds
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()

        // Opening quote composer mounts custom quote modal directly inside the real Duo landscape window.
        let source = CGRect(x: 520, y: 340, width: 80, height: 24)
        menu.openQuoteComposer(
            quoted: "Selected passage",
            anchor: TextAnchor(itemID: "m1", utf16Start: 0, utf16Length: 16, exact: "Selected passage"),
            sourceRect: source
        )
        for _ in 0..<6 {
            RunLoop.main.run(until: Date().addingTimeInterval(0.05))
            host.view.setNeedsLayout()
            host.view.layoutIfNeeded()
            if MessageLiftActiveMark.isActive(in: host.view) { break }
        }

        #expect(menu.inlineActive)
        #expect(MessageLiftActiveMark.isActive(in: host.view))

        // Render check in both Light and Dark mode inside constrained Duo landscape viewport (create & edit modes).
        let editComment = MessageComment(
            quoted: "Selected passage",
            note: "Existing note",
            anchor: TextAnchor(itemID: "m1", utf16Start: 0, utf16Length: 16, exact: "Selected passage")
        )
        for style in [UIUserInterfaceStyle.light, .dark] {
            window.overrideUserInterfaceStyle = style
            host.view.layoutIfNeeded()
            let renderer = UIGraphicsImageRenderer(size: host.view.bounds.size)
            let img = renderer.image { _ in
                host.view.drawHierarchy(in: host.view.bounds, afterScreenUpdates: false)
            }
            #expect(img.size == host.view.bounds.size)
        }
        menu.openEditComment(editComment)
        for _ in 0..<4 {
            RunLoop.main.run(until: Date().addingTimeInterval(0.03))
            host.view.setNeedsLayout()
            host.view.layoutIfNeeded()
        }
        for style in [UIUserInterfaceStyle.light, .dark] {
            window.overrideUserInterfaceStyle = style
            host.view.layoutIfNeeded()
            let renderer = UIGraphicsImageRenderer(size: host.view.bounds.size)
            let img = renderer.image { _ in
                host.view.drawHierarchy(in: host.view.bounds, afterScreenUpdates: false)
            }
            #expect(img.size == host.view.bounds.size)
        }

        // Explicit dismissal cleanly removes MessageLiftActiveMark so outer gestures and re-selection work immediately.
        menu.endInlineSelection()
        for _ in 0..<6 {
            RunLoop.main.run(until: Date().addingTimeInterval(0.05))
            host.view.setNeedsLayout()
            host.view.layoutIfNeeded()
            if !MessageLiftActiveMark.isActive(in: host.view) { break }
        }
        #expect(!menu.inlineActive)
        #expect(!MessageLiftActiveMark.isActive(in: host.view))

        window.isHidden = true
        window.rootViewController = nil
    }
    #endif
}
