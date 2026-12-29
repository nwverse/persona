#if os(iOS)
import Foundation
import SwiftUI
import Testing
@testable import Persona

/// Regression and contract tests for Track D UI primitive consolidation:
/// - Unified `ChromeCircleLabel` / `chromeCircleControl` across the 5 circular button suites and inline copies.
struct SharedChromeConsolidationTests {
    private static var appleRoot: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
    }

    @MainActor @Test func chromeCircleStylesAndGeometryPreserveHIGAndBeautifulUISurface() {
        #expect(ChromeCircleStyle.glass.usesChromeSurface)
        #expect(!ChromeCircleStyle.chip.usesChromeSurface)
        #expect(!ChromeCircleStyle.tinted.usesChromeSurface)
        #expect(!ChromeCircleStyle.bare.usesChromeSurface)
        #expect(!ChromeCircleStyle.composer.usesChromeSurface)

        let duo = ChromeCircleMetrics.duo
        #expect(duo.diameter == Theme.Size.wellXL)
        #expect(duo.tapTargetDrawn == Theme.Size.wellXL)
        #expect(duo.geometry.effectiveTapTarget == Theme.Size.tapTarget)
        #expect(duo.maxTypeSize == .xxLarge)

        let shell = ChromeCircleMetrics.shell
        #expect(shell.diameter == Theme.Size.tapTarget)
        #expect(shell.tapTargetDrawn == nil)
        #expect(shell.geometry.effectiveTapTarget == Theme.Size.tapTarget)
        #expect(shell.maxTypeSize == .xxxLarge)

        let topBar = ChromeCircleMetrics.topBar
        #expect(topBar.diameter == Theme.Size.tapTarget)
        #expect(topBar.maxTypeSize == .xxLarge)

        let chip = ChromeCircleMetrics.capsuleChip()
        #expect(chip.diameter == Theme.Size.well)
        #expect(chip.maxTypeSize == .xxLarge)

        let compact = ChromeCircleMetrics.compactFloating()
        #expect(compact.diameter == Theme.Size.wellM)
        #expect(compact.maxTypeSize == .xxLarge)

        let fixed = ChromeCircleMetrics.fixed(diameter: 42)
        #expect(fixed.diameter == 42)
        #expect(fixed.fixedFrame)
    }

    @Test func duoGlassCircleButtonReusesDuoGlassCircleLabelAndChromeSurface() throws {
        let duoSource = try String(
            contentsOf: Self.appleRoot.appending(path: "Persona/Views/DuoMasterDetail.swift"),
            encoding: .utf8
        )
        let buttonStart = try #require(duoSource.range(of: "struct DuoGlassCircleButton:"))
        let labelStart = try #require(duoSource.range(of: "struct DuoGlassCircleLabel:"))
        let headerStart = try #require(duoSource.range(of: "struct DuoSplitMasterHeader"))
        let buttonBody = String(duoSource[buttonStart.lowerBound..<labelStart.lowerBound])
        let labelBody = String(duoSource[labelStart.lowerBound..<headerStart.lowerBound])

        #expect(buttonBody.contains("DuoGlassCircleLabel(symbol: symbol, tint: tint)"))
        #expect(buttonBody.contains(".chromeCircleControl("))
        #expect(!buttonBody.contains(".surface(interactive: true, in: .circle)"))

        #expect(labelBody.contains("ChromeCircleLabel(symbol: symbol, tint: tint, style: .glass, metrics: .duo)"))
        #expect(!labelBody.contains(".surface(interactive: true, in: .circle)"))

        let circleSource = try String(
            contentsOf: Self.appleRoot.appending(path: "Persona/DesignSystem/CircleChromeButton.swift"),
            encoding: .utf8
        )
        #expect(circleSource.contains(".chromeSurface(in: Circle())"))
    }

    @Test func allFiveCircularButtonSuitesDelegateToChromeCirclePrimitives() throws {
        let checks: [(path: String, expected: [String])] = [
            (
                "Persona/DesignSystem/ShellComponents.swift",
                [
                    "ChromeCircleLabel(symbol: symbol, style: .glass, metrics: .shell)",
                    ".chromeCircleControl(",
                ]
            ),
            (
                "Persona/Views/Chat/ConversationCapsuleTopBar.swift",
                [
                    "ChromeCircleLabel(",
                    ".chromeCircleControl(",
                    "style: .chip",
                ]
            ),
            (
                "Persona/Views/Chat/CompactFloatingChrome.swift",
                [
                    "ChromeCircleLabel(symbol: symbol, tint: tint, style: .bare",
                    "style: .tinted",
                    "style: .glass",
                    ".chromeCircleControl(",
                ]
            ),
            (
                "Persona/Views/Assistant/AssistantTopBar.swift",
                [
                    "ChromeCircleLabel(symbol: symbol, style: .glass, metrics: .topBar)",
                ]
            ),
            (
                "Persona/Views/Assistant/AssistantFullSearch.swift",
                [
                    "ChromeCircleLabel(symbol: Theme.Icon.close, style: .composer, metrics: .topBar)",
                    ".chromeCircleControl(",
                ]
            ),
            (
                "Persona/Views/Shell/MoreTab.swift",
                [
                    "ChromeCircleLabel(",
                    "metrics: .fixed(diameter: height, font: Theme.Font.heading)",
                ]
            ),
        ]

        for (path, expected) in checks {
            let source = try String(
                contentsOf: Self.appleRoot.appending(path: path),
                encoding: .utf8
            )
            for snippet in expected {
                #expect(source.contains(snippet), "\(path) should contain \(snippet)")
            }
        }
    }
}
#endif
