import MarkdownUI
import SwiftUI
import Testing
import UIKit
@testable import Persona

@MainActor
struct ReadingFontsTests {
    @Test func defaultAndResetLeaveTextAndTheCodeLevelAlone() throws {
        let original = FontScheme.current
        defer { FontScheme.current = original }
        let text = AttributedString("English 中文")
        let base = Theme.Font.uiBody
        FontScheme.current = .standard
        #expect(ReadingFonts.prose(text) == text)
        #expect(ReadingFonts.selectionBody(base) == base)
        #expect(ReadingFonts.code == Theme.Font.code)
        #expect(ReadingFonts.paragraph(MarkdownContent("中文")) == nil)
        let cache = PerTextScale { FontScheme.current }
        #expect(cache.value == .standard)
        FontScheme.current = .songti
        #expect(cache.value == .songti)
        let font = ReadingFonts.codeFont(size: Theme.Level.code.size)
        #expect(font.familyName == "Google Sans Code")
        #expect(font.pointSize == Theme.Level.code.size)
        #expect(ReadingFonts.codeName == font.fontName)
        let cascade = font.fontDescriptor.object(forKey: .cascadeList) as? [UIFontDescriptor]
        #expect(cascade?.first?.postscriptName == "JetBrainsMono-Regular")
        FontScheme.current = .standard
        #expect(cache.value == .standard)
        #expect(ReadingFonts.codeName == nil)
        #expect(ReadingFonts.prose(text) == text)
    }

    @Test func mixedRunsUseSeparateFacesAndKeepLinksAndCode() throws {
        let original = FontScheme.current
        defer { FontScheme.current = original }
        FontScheme.current = .songti
        let size = Theme.Level.body.size
        let input = try AttributedString(markdown: "[English 中文](https://example.com) `run()`",
                                         options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
        let styled = ReadingFonts.prose(input, size: size)
        #expect(String(styled.characters) == String(input.characters))
        let latin = try #require(styled.range(of: "English"))
        let han = try #require(styled.range(of: "中文"))
        let code = try #require(styled.range(of: "run()"))
        let times = UIFont(name: "TimesNewRomanPSMT", size: size) ?? UIFont(name: "Times New Roman", size: size)
        let songti = UIFont(name: "Songti SC", size: size) ?? UIFont(name: "STSongti-SC-Regular", size: size)
        let fallback = Font.system(size: size, design: .serif)
        #expect(styled[latin].swiftUI.font == (times.map { Font.custom($0.fontName, fixedSize: size) } ?? fallback))
        #expect(styled[han].swiftUI.font == (songti.map { Font.custom($0.fontName, fixedSize: size) } ?? fallback))
        #expect(styled[han].link == input[han].link)
        #expect(styled[code].swiftUI.font != nil)
        #expect(styled[code].swiftUI.font != styled[latin].swiftUI.font)
        #expect(ReadingFonts.paragraph(MarkdownContent("English 中文")) != nil)
        #expect(ReadingFonts.paragraph(MarkdownContent("![alt](image.png) 中文")) == nil)
    }

    @Test func switchingFamiliesInvalidatesTableWidthsButNotHeaderMetrics() {
        let original = FontScheme.current
        defer { FontScheme.current = original }
        let table = MarkdownContent("| Heading | B |\n| --- | --- |\n| x | English example text |")
        let size = Theme.Level.body.size
        let preparation = MarkdownTablePreparation()
        FontScheme.current = .standard
        let before = preparation.measure(table, fontSize: size)
        FontScheme.current = .songti
        let after = preparation.measure(table, fontSize: size)
        #expect(before.natural.first == after.natural.first)
        #expect(after.natural == MarkdownTableText.measureForReading(table.renderMarkdown(), fontSize: size).natural)
        FontScheme.current = .standard
        #expect(preparation.measure(table, fontSize: size).natural == before.natural)
    }

    @Test func englishMarkdownAndDynamicTextUseTheSameReadingFaceAsSelection() {
        let original = FontScheme.current
        defer { FontScheme.current = original }
        FontScheme.current = .songti
        let base = Theme.Font.uiBody
        let selection = ReadingFonts.selectionBody(base)
        #expect(selection.pointSize == base.pointSize)
        // The MarkdownUI fast path does not reparse Latin-only prose.
        #expect(ReadingFonts.paragraph(MarkdownContent("English only.")) == nil)
        let words = ReadingFonts.prose(AttributedString("English"))
        let size = Theme.Level.body.size
        if let times = UIFont(name: "TimesNewRomanPSMT", size: size) ?? UIFont(name: "Times New Roman", size: size) {
            #expect(selection.familyName == times.familyName)
            #expect(ReadingFonts.markdownFamily == .custom(times.fontName))
            #expect(words.swiftUI.font == Font.custom(times.fontName, size: size, relativeTo: .body))
        } else {
            #expect(ReadingFonts.markdownFamily == .system(.serif))
            #expect(words.swiftUI.font == Theme.Font.serifBody)
        }
        if let songti = UIFont(name: "Songti SC", size: size) ?? UIFont(name: "STSongti-SC-Regular", size: size) {
            let cascade = selection.fontDescriptor.object(forKey: .cascadeList) as? [UIFontDescriptor]
            #expect(cascade?.first?.postscriptName == songti.fontName)
        }
    }
}
