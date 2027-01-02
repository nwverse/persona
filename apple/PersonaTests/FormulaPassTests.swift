import Foundation
import Testing
import UIKit
@testable import Persona

/// Inline formulas waiting together are drawn in one pass of the page and one snapshot, not while a chat is being
/// scrolled, and ahead of the rows that show them (#53195). The pictures are the ones each formula has drawn alone.
@MainActor @Suite(.serialized, .timeLimit(.minutes(2)))
struct FormulaPassTests {
    /// A page that answers at once: each formula is 10 × 10 points, one under the other.
    @MainActor private final class Page: MarkdownRenderRowsPage {
        var onTermination: (() -> Void)?
        private(set) var passes: [[String]] = []
        private(set) var alone: [String] = []
        private(set) var snapshots: [CGRect] = []
        var invalid: Set<String> = []
        /// Passes of several formulas fail as a whole.
        var failsPasses = false

        func load(_ complete: @escaping (Result<Void, MarkdownRenderer.Failure>) -> Void) { complete(.success(())) }

        func render(_ kind: MarkdownRenderer.Kind, _ source: String, dark: Bool, points: CGFloat,
                    completion: @escaping (Result<MarkdownRenderer.Drawing, MarkdownRenderer.Failure>) -> Void) {
            alone.append(source)
            completion(invalid.contains(source) ? .failure(Self.syntax) : .success(Self.drawing(0)))
        }

        func renderRows(_ sources: [String], points: CGFloat,
                        completion: @escaping (Result<[Result<MarkdownRenderer.Drawing, MarkdownRenderer.Failure>], MarkdownRenderer.Failure>) -> Void) {
            passes.append(sources)
            if failsPasses { return completion(.failure(.unavailable)) }
            completion(.success(sources.enumerated().map { i, source in
                invalid.contains(source) ? .failure(Self.syntax) : .success(Self.drawing(i))
            }))
        }

        func snapshot(_ rect: CGRect, completion: @escaping (Result<UIImage, MarkdownRenderer.Failure>) -> Void) {
            snapshots.append(rect)
            completion(.success(UIGraphicsImageRenderer(size: rect.size).image { context in
                UIColor.black.setFill()
                context.fill(CGRect(origin: .zero, size: rect.size))
            }))
        }

        func discard() {}

        static let syntax = MarkdownRenderer.Failure(message: "Expected group after '_'", isRetryable: false)

        private static func drawing(_ row: Int) -> MarkdownRenderer.Drawing {
            let y = 64 + CGFloat(row) * 20
            return .init(rect: CGRect(x: 64, y: y, width: 10, height: 10), line: .init(baseline: y + 8, top: y, bottom: y + 10))
        }
    }

    @MainActor private final class Asked {
        var results: [String: Result<UIImage, any Error>] = [:]

        func ask(_ renderer: MarkdownRenderer, _ sources: [String], points: CGFloat = 17) {
            for source in sources {
                Task {
                    do {
                        results[source] = .success(try await renderer.image(.inlineMath, source, dark: false, points: points))
                    } catch {
                        results[source] = .failure(error)
                    }
                }
            }
        }
    }

    private func renderer(_ page: Page, longestHold: Duration = .seconds(30)) -> MarkdownRenderer {
        MarkdownRenderer(longestHold: longestHold, cacheDirectory: URL(fileURLWithPath: "/dev/null", isDirectory: true)) { page }
    }

    private func sources(_ n: Int, _ name: String = "x") -> [String] { (0..<n).map { "\(name)_{\($0)}" } }

    /// Lets everything asked for reach the renderer's queue.
    private func settle() async throws { try await Task.sleep(for: .milliseconds(150)) }

    @Test func waitingFormulasShareOnePassAndOneSnapshot() async throws {
        let page = Page(), asked = Asked()
        let renderer = renderer(page)
        renderer.setScrolling(true) // so that all of them wait
        asked.ask(renderer, sources(8))
        try await settle()
        renderer.setScrolling(false)
        try await waitUntil("all are drawn") { asked.results.count == 8 }
        #expect(page.passes.count == 1 && Set(page.passes[0]) == Set(sources(8)))
        #expect(page.snapshots.count == 1, "one snapshot for eight formulas")
        #expect(page.alone.isEmpty)
        for (source, result) in asked.results {
            let image = try result.get()
            #expect(image.size == CGSize(width: 10, height: 10), "\(source)")
            #expect(image.baselineOffsetFromBottom == 2 && image.renderingMode == .alwaysTemplate)
            #expect(renderer.cached(.inlineMath, source, dark: false, points: 17) === image)
        }
    }

    @Test func aPassHoldsSoManyFormulasOfOneSize() async throws {
        let page = Page(), asked = Asked()
        let renderer = renderer(page)
        renderer.setScrolling(true)
        asked.ask(renderer, sources(MarkdownRenderer.together + 3))
        try await settle()
        asked.ask(renderer, sources(2, "big"), points: 40)
        try await settle()
        renderer.setScrolling(false)
        try await waitUntil("all are drawn") { asked.results.count == MarkdownRenderer.together + 5 }
        #expect(page.passes.map(\.count) == [MarkdownRenderer.together, 3, 2])
        #expect(Set(page.passes.last ?? []) == Set(sources(2, "big")), "another text size is another pass")
    }

    @Test func nothingIsDrawnWhileTheListMoves() async throws {
        let page = Page(), asked = Asked()
        let renderer = renderer(page)
        renderer.setScrolling(true)
        asked.ask(renderer, ["a"])
        try await settle()
        renderer.setScrolling(true) // the finger lifts and the list glides on
        try await settle()
        #expect(page.alone.isEmpty && page.passes.isEmpty && page.snapshots.isEmpty && asked.results.isEmpty)
        renderer.setScrolling(false)
        try await waitUntil("it is drawn once the list rests") { asked.results.count == 1 }
        #expect(page.alone == ["a"])
        // What is in memory is there at once, whatever the list does.
        renderer.setScrolling(true)
        _ = try await renderer.image(.inlineMath, "a", dark: false, points: 17)
        #expect(page.alone == ["a"])
    }

    /// A chat that goes away mid-glide never says its list stopped.
    @Test func aHoldEndsByItself() async throws {
        let page = Page(), asked = Asked()
        let renderer = renderer(page, longestHold: .milliseconds(300))
        renderer.setScrolling(true)
        asked.ask(renderer, sources(3))
        try await settle()
        #expect(asked.results.isEmpty)
        try await waitUntil("the hold ran out") { asked.results.count == 3 }
        #expect(page.passes.count == 1)
    }

    @Test func aFormulaThatCannotBeReadFailsAlone() async throws {
        let page = Page(), asked = Asked()
        page.invalid = ["x_{1}"]
        let renderer = renderer(page)
        renderer.setScrolling(true)
        asked.ask(renderer, sources(3))
        try await settle()
        renderer.setScrolling(false)
        try await waitUntil("all are answered") { asked.results.count == 3 }
        #expect((try? asked.results["x_{0}"]?.get()) != nil && (try? asked.results["x_{2}"]?.get()) != nil)
        #expect(throws: MarkdownRenderer.Failure.self) { try asked.results["x_{1}"]?.get() }
        #expect(page.alone.isEmpty, "KaTeX's message is kept: nothing is drawn again")
        await #expect(throws: MarkdownRenderer.Failure.self) { try await renderer.image(.inlineMath, "x_{1}", dark: false, points: 17) }
        #expect(page.passes.count == 1)
    }

    @Test func aPassThatFailsIsDrawnOneByOne() async throws {
        let page = Page(), asked = Asked()
        page.failsPasses = true
        let renderer = renderer(page)
        renderer.setScrolling(true)
        asked.ask(renderer, sources(3))
        try await settle()
        renderer.setScrolling(false)
        try await waitUntil("all are drawn") { asked.results.count == 3 }
        #expect(page.passes.count == 1 && Set(page.alone) == Set(sources(3)))
        #expect(asked.results.values.allSatisfy { (try? $0.get()) != nil })
    }

    @Test func formulasDrawnAheadAreThereWhenTheirRowShows() async throws {
        let page = Page(), asked = Asked()
        let renderer = renderer(page)
        renderer.setScrolling(true)
        await renderer.warm(sources(20, "ahead"), points: 17)
        asked.ask(renderer, ["shown", "ahead_{19}"])
        try await settle()
        renderer.setScrolling(false)
        try await waitUntil("everything is drawn") {
            sources(20, "ahead").allSatisfy { renderer.cached(.inlineMath, $0, dark: false, points: 17) != nil }
        }
        #expect(Set(page.passes.first ?? []) == ["shown", "ahead_{19}"], "what shows goes first, also when it was asked for ahead")
        let drawn = page.passes.count
        _ = try await renderer.image(.inlineMath, "ahead_{3}", dark: false, points: 17)
        await renderer.warm(sources(20, "ahead"), points: 17)
        #expect(page.passes.count == drawn && page.alone.isEmpty, "nothing is drawn twice")
    }

    @Test func aRepliesFormulasAreReadWithItsText() {
        let scope = "formulas-\(UUID().uuidString)"
        func reply(_ seq: Int, _ text: String) -> Item {
            Item(id: "\(seq)#0", seq: seq, ts: nil, role: "assistant", kind: .text, text: text)
        }
        let items = [reply(1, "The share is $a_1$ of $b$."), reply(2, "It costs $5 to $10."), reply(3, "Then $b$ and \\(c^2\\).")]
        #expect(RowMemo.formulas(items, scope: scope, limit: 10) == ["b", "c^2", "a_1"])
        #expect(RowMemo.formulas(items, scope: scope, limit: 1) == ["b"])
    }

    /// The real page: a formula cut out of a pass has the pixels, size and baseline it has drawn alone.
    @Test(arguments: [17, 53] as [CGFloat])
    func aFormulaFromAPassIsTheOneDrawnAlone(points: CGFloat) async throws {
        try await waitUntil("the test host has a window for WebKit") {
            UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.contains { !$0.windows.isEmpty }
        }
        let formulas = ["L_i", "B_{kv}", "\\sum L_i", "x_i^2", "\\frac{a}{b}", "\\underbrace{a+b}_{n}", "\\hat{y}=\\sqrt{x^2+1}",
                        "\\int_0^1 f(x)\\,dx", "\\smash{y^{x^2}}", "O(n \\log n)"]
        let dirs = (0..<2).map { _ in FileManager.default.temporaryDirectory.appending(path: "formula-pass-\(UUID().uuidString)", directoryHint: .isDirectory) }
        defer { for dir in dirs { try? FileManager.default.removeItem(at: dir) } }
        let one = MarkdownRenderer(cacheDirectory: dirs[0]), many = MarkdownRenderer(longestHold: .seconds(30), cacheDirectory: dirs[1])
        var alone: [String: UIImage] = [:]
        for tex in formulas { alone[tex] = try await one.image(.inlineMath, tex, dark: false, points: points) }
        #expect(one.snapshotsForTests == formulas.count)

        let asked = Asked()
        many.setScrolling(true)
        asked.ask(many, formulas, points: points)
        try await settle()
        many.setScrolling(false)
        try await waitUntil("the pass is drawn", seconds: 20) { asked.results.count == formulas.count }
        #expect(many.snapshotsForTests == 1, "ten formulas, one snapshot")
        for tex in formulas {
            let a = try #require(alone[tex]), b = try #require(asked.results[tex]).get()
            #expect(a.size == b.size && a.scale == b.scale, "\(tex): \(a.size) alone, \(b.size) in a pass")
            #expect(abs((a.baselineOffsetFromBottom ?? -1) - (b.baselineOffsetFromBottom ?? -2)) < 0.01, "\(tex)")
            #expect(b.renderingMode == .alwaysTemplate)
            // A root and a brace are drawn as paths far longer than the formula, cut to its width.
            #expect(a.size.width < points * 12, "\(tex) at \(points) pt is \(a.size.width) pt wide")
            let off = zip(try alpha(a), try alpha(b)).map { abs(Int($0) - Int($1)) }
            // One step of 255 is the rounding of a path's edge further down the page.
            #expect((off.max() ?? 0) <= 1, "\(tex) at \(points) pt: \(off.count { $0 > 0 }) of \(off.count) pixels differ, by up to \(off.max() ?? 0) of 255")
        }
    }

    /// A picture is as wide as its formula and cuts nothing off: what KaTeX clips is left out of the measure (a root's line
    /// and a brace are paths 400 em long), what it draws is not, and a clear column stays on the right.
    @Test func aFormulasPictureHoldsAllOfItAndNoMore() async throws {
        try await waitUntil("the test host has a window for WebKit") {
            UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.contains { !$0.windows.isEmpty }
        }
        let dir = FileManager.default.temporaryDirectory.appending(path: "formula-width-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: dir) }
        let renderer = MarkdownRenderer(cacheDirectory: dir)
        for tex in ["\\sqrt{x}", "\\sqrt[3]{x^2+y^2}", "\\overbrace{a+b}^{n}", "\\underbrace{a+b}_{n}", "\\widehat{abc}", "\\vec{v}", "\\overline{AB}",
                    "\\xrightarrow{f}", "\\overrightarrow{AB}", "\\cancel{x}", "\\begin{pmatrix}a&b\\\\c&d\\end{pmatrix}", "\\left(\\frac{a}{b}\\right)"] {
            let image = try await renderer.image(.inlineMath, tex, dark: false, points: 17)
            let cg = try #require(image.cgImage), ink = try alpha(image)
            func column(_ x: Int) -> Bool { (0..<cg.height).contains { ink[$0 * cg.width + x] > 0 } }
            let last = try #require((0..<cg.width).last(where: column), "\(tex) is empty")
            #expect(last < cg.width - 1, "\(tex) is cut on the right")
            #expect(CGFloat(cg.width - 1 - last) / image.scale <= 6, "\(tex): \(image.size.width) pt wide, its ink ends at \(CGFloat(last) / image.scale)")
        }
    }

    /// How opaque each pixel is: all a template image shows.
    private func alpha(_ image: UIImage) throws -> [UInt8] {
        let cg = try #require(image.cgImage)
        let context = try #require(CGContext(data: nil, width: cg.width, height: cg.height, bitsPerComponent: 8, bytesPerRow: cg.width * 4,
                                             space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue))
        context.draw(cg, in: CGRect(x: 0, y: 0, width: cg.width, height: cg.height))
        let bytes = try #require(context.data).assumingMemoryBound(to: UInt8.self)
        return (0..<cg.width * cg.height).map { bytes[$0 * 4 + 3] }
    }

    private func waitUntil(_ description: String, seconds: Int = 5, _ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now + .seconds(seconds)
        while !condition(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        try #require(condition(), "\(description)")
    }
}
