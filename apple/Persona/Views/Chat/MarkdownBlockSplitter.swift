import CoreGraphics
import Foundation
import PersonaKit

/// Splits finished reply Markdown into a sequence of hybrid blocks:
/// - `.text`: merged consecutive prose blocks (paragraphs, H1–H6 headings, ordered/unordered & nested lists,
///   ordinary short blockquotes, horizontal rules) rendered by single-engine TextKit 2 `MarkdownTextBlockView`.
/// - `.rich`: non-text blocks (fenced/indented code blocks, GFM tables, display math/mermaid, picture runs,
///   assistant cards, foldable long blockquotes, and paragraphs containing inline formulas or images)
///   rendered in-place by existing SwiftUI components (`ReplyCodeBlock`, `FittedTable`, `RenderedBlock`,
///   `ReplyPictureRun`, `AssistantViewCard`, `ReplyQuote`, `InlineFormula`).
nonisolated enum MarkdownBlockSplitter {
    enum Kind: Equatable, Sendable {
        case text
        case rich
    }

    struct Block: Equatable, Sendable {
        var id: Int
        var kind: Kind
        var markdown: String
        /// Vertical gap above this block matching `ReplyMetrics` (`max(prev.bottom, next.top)`). Zero for first block.
        var topGap: CGFloat
    }

    /// Maximum line count and character count for an inline blockquote rendered directly in TextKit 2;
    /// longer quotes stay `.rich` so `ReplyQuote`'s fold/unfold disclosure continues working.
    static let maxInlineQuoteLines = 5
    static let maxInlineQuoteChars = 240

    private struct RawChunk {
        var kind: Kind
        var lines: [String]
        var topMargin: CGFloat
        var bottomMargin: CGFloat
    }

    static func split(_ markdown: String) -> [Block] {
        guard !markdown.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return [] }
        let allLines = markdown.components(separatedBy: "\n")

        // Collect top-level link reference definitions (`[ref]: url`) outside fences so every rich block
        // can resolve reference links even after splitting.
        let definitions = extractLinkDefinitions(allLines)

        var chunks: [RawChunk] = []
        var i = 0
        while i < allLines.count {
            let raw = allLines[i]
            let trimmed = raw.trimmingCharacters(in: .whitespaces)
            if trimmed.isEmpty {
                i += 1
                continue
            }

            let indent = leadingSpaces(raw)

            // 1. Fenced code block (code, math, mermaid, persona-view, persona-card, persona-images).
            if indent < 4, let fence = MarkdownFence.opening(trimmed) {
                var blockLines = [raw]
                i += 1
                while i < allLines.count {
                    let next = allLines[i]
                    blockLines.append(next)
                    i += 1
                    if fence.isClosed(by: next.trimmingCharacters(in: .whitespaces)) {
                        break
                    }
                }
                chunks.append(RawChunk(
                    kind: .rich,
                    lines: blockLines,
                    topMargin: ReplyMetrics.codeTop,
                    bottomMargin: ReplyMetrics.codeBottom
                ))
                continue
            }

            // 2. Display math block (`$$` or `\[` ... `\]`).
            if indent < 4, trimmed == "$$" || trimmed == "\\[" {
                let close = trimmed == "$$" ? "$$" : "\\]"
                var blockLines = [raw]
                i += 1
                while i < allLines.count {
                    let next = allLines[i]
                    blockLines.append(next)
                    i += 1
                    if next.trimmingCharacters(in: .whitespaces) == close {
                        break
                    }
                }
                chunks.append(RawChunk(
                    kind: .rich,
                    lines: blockLines,
                    topMargin: ReplyMetrics.codeTop,
                    bottomMargin: ReplyMetrics.codeBottom
                ))
                continue
            }

            // 3. Indented code block (4+ spaces at top level, outside a list).
            if indent >= 4 {
                var blockLines = [raw]
                i += 1
                while i < allLines.count {
                    let next = allLines[i]
                    let nextTrimmed = next.trimmingCharacters(in: .whitespaces)
                    if nextTrimmed.isEmpty {
                        // Look ahead: stay in indented code block if another 4-space indented line follows.
                        var j = i + 1
                        while j < allLines.count, allLines[j].trimmingCharacters(in: .whitespaces).isEmpty { j += 1 }
                        if j < allLines.count, leadingSpaces(allLines[j]) >= 4 {
                            blockLines.append(next)
                            i += 1
                            continue
                        }
                        break
                    }
                    if leadingSpaces(next) >= 4 {
                        blockLines.append(next)
                        i += 1
                    } else {
                        break
                    }
                }
                chunks.append(RawChunk(
                    kind: .rich,
                    lines: blockLines,
                    topMargin: ReplyMetrics.codeTop,
                    bottomMargin: ReplyMetrics.codeBottom
                ))
                continue
            }

            // 4. GFM table (header line with `|` followed by delimiter row `| --- |`).
            if indent < 4, trimmed.contains("|"), i + 1 < allLines.count, isDelimiterRow(allLines[i + 1]) {
                var blockLines = [raw, allLines[i + 1]]
                i += 2
                while i < allLines.count {
                    let next = allLines[i]
                    let nextTrimmed = next.trimmingCharacters(in: .whitespaces)
                    guard !nextTrimmed.isEmpty, nextTrimmed.contains("|") else { break }
                    blockLines.append(next)
                    i += 1
                }
                chunks.append(RawChunk(
                    kind: .rich,
                    lines: blockLines,
                    topMargin: ReplyMetrics.codeTop,
                    bottomMargin: ReplyMetrics.codeBottom
                ))
                continue
            }

            // 5. Thematic break / horizontal rule (`---`, `***`, `___`).
            if indent < 4, isHorizontalRule(trimmed) {
                chunks.append(RawChunk(
                    kind: .text,
                    lines: [raw],
                    topMargin: 12,
                    bottomMargin: 12
                ))
                i += 1
                continue
            }

            // 6. ATX Heading (`#` .. `######`).
            if indent < 4, let level = atxHeadingLevel(trimmed) {
                let margins = headingMargins(level)
                let kind: Kind = containsInlineMediaOrFormula(trimmed) ? .rich : .text
                chunks.append(RawChunk(
                    kind: kind,
                    lines: [raw],
                    topMargin: margins.top,
                    bottomMargin: margins.bottom
                ))
                i += 1
                continue
            }

            // 7. Blockquote (`> ...`). Short plain quotes go to TextKit 2; long foldable quotes or nested rich quotes go to SwiftUI `ReplyQuote`.
            if indent < 4, trimmed.hasPrefix(">") {
                var blockLines = [raw]
                i += 1
                while i < allLines.count {
                    let next = allLines[i]
                    let nextTrimmed = next.trimmingCharacters(in: .whitespaces)
                    guard !nextTrimmed.isEmpty, nextTrimmed.hasPrefix(">") else { break }
                    blockLines.append(next)
                    i += 1
                }
                let stripped = blockLines.map { line -> String in
                    let t = line.trimmingCharacters(in: .whitespaces)
                    var rest = t.dropFirst()
                    if rest.first == " " { rest = rest.dropFirst() }
                    return String(rest)
                }
                let charCount = stripped.reduce(0) { $0 + $1.count }
                let hasComplexInner = stripped.contains { line in
                    let t = line.trimmingCharacters(in: .whitespaces)
                    return MarkdownFence.opening(t) != nil
                        || containsInlineMediaOrFormula(t)
                        || t.hasPrefix(">")
                        || t.hasPrefix("|")
                }
                let isLongQuote = blockLines.count > maxInlineQuoteLines || charCount > maxInlineQuoteChars
                let kind: Kind = (isLongQuote || hasComplexInner) ? .rich : .text
                chunks.append(RawChunk(
                    kind: kind,
                    lines: blockLines,
                    topMargin: 4,
                    bottomMargin: ReplyMetrics.paragraphBottom
                ))
                continue
            }

            // 8. List (ordered / unordered, including nested items and continuations).
            if indent < 4, isListItemStart(trimmed) {
                var blockLines = [raw]
                i += 1
                var hasRichInner = containsInlineMediaOrFormula(raw)
                while i < allLines.count {
                    let next = allLines[i]
                    let nextTrimmed = next.trimmingCharacters(in: .whitespaces)
                    if nextTrimmed.isEmpty {
                        // Loose list: continue if next non-empty line is a list item or indented continuation.
                        var j = i + 1
                        while j < allLines.count, allLines[j].trimmingCharacters(in: .whitespaces).isEmpty { j += 1 }
                        if j < allLines.count {
                            let peek = allLines[j]
                            let peekTrimmed = peek.trimmingCharacters(in: .whitespaces)
                            if isListItemStart(peekTrimmed) || leadingSpaces(peek) >= 2 {
                                blockLines.append(next)
                                i += 1
                                continue
                            }
                        }
                        break
                    }
                    let nextIndent = leadingSpaces(next)
                    if nextIndent < 4 && (MarkdownFence.opening(nextTrimmed) != nil || atxHeadingLevel(nextTrimmed) != nil || isHorizontalRule(nextTrimmed) || nextTrimmed.hasPrefix(">")) {
                        break
                    }
                    if nextIndent < 4, nextTrimmed.contains("|"), i + 1 < allLines.count, isDelimiterRow(allLines[i + 1]) {
                        break
                    }
                    if nextIndent >= 2, MarkdownFence.opening(nextTrimmed) != nil {
                        hasRichInner = true
                    }
                    if containsInlineMediaOrFormula(next) {
                        hasRichInner = true
                    }
                    blockLines.append(next)
                    i += 1
                }
                chunks.append(RawChunk(
                    kind: hasRichInner ? .rich : .text,
                    lines: blockLines,
                    topMargin: 0,
                    bottomMargin: ReplyMetrics.paragraphBottom
                ))
                continue
            }

            // 9. Link reference definition line (`[id]: url`) — keep in `.text` / ignore standalone empty visual.
            if indent < 4, isLinkDefinitionLine(raw) {
                i += 1
                continue
            }

            // 10. Ordinary paragraph (continues until blank line or interrupting block starter).
            var blockLines = [raw]
            var hasRichInline = containsInlineMediaOrFormula(raw)
            i += 1
            while i < allLines.count {
                let next = allLines[i]
                let nextTrimmed = next.trimmingCharacters(in: .whitespaces)
                if nextTrimmed.isEmpty { break }
                let nextIndent = leadingSpaces(next)
                if nextIndent < 4 {
                    if MarkdownFence.opening(nextTrimmed) != nil
                        || nextTrimmed == "$$"
                        || nextTrimmed == "\\["
                        || atxHeadingLevel(nextTrimmed) != nil
                        || isHorizontalRule(nextTrimmed)
                        || nextTrimmed.hasPrefix(">")
                        || isListItemStart(nextTrimmed)
                        || (nextTrimmed.contains("|") && i + 1 < allLines.count && isDelimiterRow(allLines[i + 1])) {
                        break
                    }
                }
                if containsInlineMediaOrFormula(next) {
                    hasRichInline = true
                }
                blockLines.append(next)
                i += 1
            }
            chunks.append(RawChunk(
                kind: hasRichInline ? .rich : .text,
                lines: blockLines,
                topMargin: 0,
                bottomMargin: ReplyMetrics.paragraphBottom
            ))
        }

        // Coalesce consecutive `.text` chunks into a single `.text` block so dragging selection crosses
        // paragraphs, headings, lists, and ordinary quotes seamlessly inside one TextKit 2 view.
        var merged: [RawChunk] = []
        for chunk in chunks {
            if chunk.kind == .text, let last = merged.last, last.kind == .text {
                var combined = last
                combined.lines.append("")
                combined.lines.append(contentsOf: chunk.lines)
                combined.bottomMargin = chunk.bottomMargin
                merged[merged.count - 1] = combined
            } else {
                merged.append(chunk)
            }
        }

        let defSuffix = definitions.isEmpty ? "" : "\n\n" + definitions.joined(separator: "\n")
        var blocks: [Block] = []
        blocks.reserveCapacity(merged.count)
        for (idx, chunk) in merged.enumerated() {
            let body = chunk.lines.joined(separator: "\n")
            let text = chunk.kind == .rich && !defSuffix.isEmpty ? body + defSuffix : body
            let gap: CGFloat = idx == 0 ? 0 : max(merged[idx - 1].bottomMargin, chunk.topMargin)
            blocks.append(Block(id: idx, kind: chunk.kind, markdown: text, topGap: gap))
        }
        return blocks
    }

    // MARK: - Line classifiers

    static func leadingSpaces(_ line: String) -> Int {
        var n = 0
        for c in line {
            if c == " " { n += 1 } else if c == "\t" { n += 4 } else { break }
        }
        return n
    }

    static func atxHeadingLevel(_ trimmed: String) -> Int? {
        let hashes = trimmed.prefix { $0 == "#" }.count
        guard (1...6).contains(hashes) else { return nil }
        let rest = trimmed.dropFirst(hashes)
        guard rest.isEmpty || rest.first == " " || rest.first == "\t" else { return nil }
        return hashes
    }

    static func headingMargins(_ level: Int) -> (top: CGFloat, bottom: CGFloat) {
        switch level {
        case 1: (ReplyMetrics.heading1.top, ReplyMetrics.heading1.bottom)
        case 2: ReplyMetrics.heading2
        case 3: ReplyMetrics.heading3
        default: (ReplyMetrics.heading4.top, ReplyMetrics.heading4.bottom)
        }
    }

    static func isHorizontalRule(_ trimmed: String) -> Bool {
        let marks = trimmed.filter { $0 != " " && $0 != "\t" }
        guard let c = marks.first, "-*_".contains(c), marks.count >= 3 else { return false }
        return marks.allSatisfy { $0 == c }
    }

    static func isDelimiterRow(_ line: String) -> Bool {
        let t = line.trimmingCharacters(in: .whitespaces)
        guard t.contains("|"), t.contains("-") else { return false }
        return t.allSatisfy { "|-: \t".contains($0) }
    }

    static func isListItemStart(_ trimmed: String) -> Bool {
        if let c = trimmed.first, "-*+".contains(c), trimmed.dropFirst().first == " " {
            return true
        }
        let digits = trimmed.prefix { $0.isASCII && $0.isNumber }
        guard (1...9).contains(digits.count) else { return false }
        let rest = trimmed.dropFirst(digits.count)
        return (rest.first == "." || rest.first == ")") && rest.dropFirst().first == " "
    }

    static func containsInlineMediaOrFormula(_ line: String) -> Bool {
        if line.contains("![") || line.contains("persona-math:") { return true }
        return false
    }

    private static let linkDefRegex = try! NSRegularExpression(pattern: #"^ {0,3}\[[^\]]+\]:\s*\S"#)

    private static func isLinkDefinitionLine(_ line: String) -> Bool {
        let ns = line as NSString
        return linkDefRegex.firstMatch(in: line, range: NSRange(location: 0, length: ns.length)) != nil
    }

    private static func extractLinkDefinitions(_ lines: [String]) -> [String] {
        var defs: [String] = []
        var fence: MarkdownFence?
        for line in lines {
            let t = line.trimmingCharacters(in: .whitespaces)
            if let f = fence {
                if f.isClosed(by: t) { fence = nil }
                continue
            }
            if let f = MarkdownFence.opening(t) {
                fence = f
                continue
            }
            if isLinkDefinitionLine(line) {
                defs.append(line)
            }
        }
        return defs
    }
}
