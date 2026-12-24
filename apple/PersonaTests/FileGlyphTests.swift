import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// A file's icon and color by its name (`FileGlyph`): the list of extensions the web has too (`spec/fixtures/file-kinds`),
/// and colors that read as an icon wherever the app draws one.
@MainActor
struct FileGlyphTests {
    private struct Fixture: Decodable {
        struct Kind: Decodable {
            var kind: String
            var color: String?
            var extensions: [String]
        }
        var kinds: [Kind]
        var other: [String]
    }

    private static func fixture() throws -> Fixture {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: root.appending(path: "spec/fixtures/file-kinds/kinds.json")))
    }

    @Test func everyExtensionHasItsKind() throws {
        let fixture = try Self.fixture()
        #expect(fixture.kinds.count == FileGlyph.allCases.count - 1) // every kind but `other`
        for row in fixture.kinds {
            for ext in row.extensions {
                for path in ["a.\(ext)", "/work/复习 资料.\(ext.uppercased())"] {
                    #expect(String(describing: FileGlyph(path)) == row.kind, "\(path)")
                }
            }
            let glyph = try #require(row.extensions.first.map { FileGlyph("a.\($0)") })
            #expect((glyph.tint != nil) == (row.color != nil), "\(row.kind)")
        }
        for name in fixture.other { #expect(FileGlyph(name) == .other, "\(name)") }
    }

    @Test func aFileTheAppDoesNotKnowIsPlain() {
        #expect(FileViewer.symbol(for: "/work/invite.ics") == Theme.Icon.file)
        #expect(FileViewer.symbol(for: "/work/notes/") == Theme.Icon.folder)
        #expect(FileGlyph("/work/old.pdf/") == .other) // a folder, so not red
        #expect(FileViewer.symbol(for: "/work/app.swift") == Theme.Icon.code)
    }

    @Test func coloredKindsDifferInShapeToo() {
        let colored = FileGlyph.allCases.filter { $0.tint != nil }
        #expect(colored.count == 7)
        #expect(Set(colored.map(\.symbol)).count == colored.count)
    }

    /// 3:1 as an icon on the page, a grouped page, a card and a sheet.
    @Test func everyColorReadsOnEveryBackground() {
        let grounds: [UIColor] = [.systemBackground, .systemGroupedBackground, .secondarySystemBackground, .secondarySystemGroupedBackground, .tertiarySystemBackground]
        for (look, style) in [("light", UIUserInterfaceStyle.light), ("dark", .dark)] {
            for glyph in FileGlyph.allCases {
                guard let tint = glyph.tint else { continue }
                for (i, ground) in grounds.enumerated() {
                    #expect(StyleSpecTests.contrast(tint, Color(uiColor: ground), style) >= 3, "\(glyph) \(look) ground \(i)")
                }
            }
        }
    }

    /// 3:1 on the tile a sent file's card has: 14% of the icon's own color over the card.
    @Test func everyColorReadsOnItsOwnTile() {
        for (look, style) in [("light", UIUserInterfaceStyle.light), ("dark", .dark)] {
            let traits = UITraitCollection(userInterfaceStyle: style)
            for glyph in FileGlyph.allCases {
                guard let tint = glyph.tint else { continue }
                let tile = Self.mix(UIColor(tint).resolvedColor(with: traits), 0.14, over: UIColor.secondarySystemBackground.resolvedColor(with: traits))
                #expect(StyleSpecTests.contrast(tint, Color(uiColor: tile), style) >= 3, "\(glyph) \(look)")
            }
        }
    }

    private static func mix(_ top: UIColor, _ share: CGFloat, over under: UIColor) -> UIColor {
        func parts(_ c: UIColor) -> [CGFloat] {
            var r: CGFloat = 0, g: CGFloat = 0, b: CGFloat = 0, a: CGFloat = 0
            c.getRed(&r, green: &g, blue: &b, alpha: &a)
            return [r, g, b]
        }
        let c = zip(parts(top), parts(under)).map { $0 * share + $1 * (1 - share) }
        return UIColor(red: c[0], green: c[1], blue: c[2], alpha: 1)
    }
}
