#if os(iOS)
import Foundation
import PersonaKit
import SwiftUI
import UIKit

// MARK: - Custom TextKit 2 attributes for same-layer rendering & hit-testing

extension NSAttributedString.Key {
    /// Marks inline code spans so `MarkdownTextBlockView.draw(_:)` paints subtle rounded capsule backgrounds.
    nonisolated static let tk2InlineCode = NSAttributedString.Key("PersonaTK2InlineCode")
    /// Marks lines inside an ordinary blockquote (value: block identifier `NSNumber`) for card fill + left accent bar.
    nonisolated static let tk2QuoteBlock = NSAttributedString.Key("PersonaTK2QuoteBlock")
    /// Marks a horizontal rule paragraph for hairline drawing.
    nonisolated static let tk2Rule = NSAttributedString.Key("PersonaTK2Rule")
    /// Destination URL for tap hit-testing (web link, `PathLinkURL`, `PersonPillURL`, or `CodeCopyURL`).
    /// Stored separately from `.link` so UIKit does not override custom ink/underline on inline code or person pills.
    nonisolated static let tk2Link = NSAttributedString.Key("PersonaTK2Link")
    /// Persistent inline quote highlight identifier (`UUID` matching `MessageComment.id`), painted in `draw(_:)`
    /// via `NSTextLayoutManager.enumerateTextSegments` and hit-tested on tap for Edit / Remove.
    nonisolated static let tk2QuoteHighlightID = NSAttributedString.Key("PersonaTK2QuoteHighlightID")
    /// Clean clipboard replacement for layout-only room characters (`InlineCodeGap.thin`, `PathMarkdown.mark`,
    /// `PersonRefs.pillMark`), so copying and quoting never leak invisible marker characters.
    nonisolated static let tk2CopySource = NSAttributedString.Key("PersonaTK2CopySource")
    /// Marks a list bullet/number marker + tab prefix.
    nonisolated static let tk2ListMarker = NSAttributedString.Key("PersonaTK2ListMarker")
    /// Inline file icon metadata drawn inside `PathMarkdown.mark` reservation slots.
    nonisolated static let tk2FileIcon = NSAttributedString.Key("PersonaTK2FileIcon")
    /// Inline person pill metadata drawn behind `PersonPillURL` runs with circular avatar/monogram in `PersonRefs.pillMark`.
    nonisolated static let tk2PersonPill = NSAttributedString.Key("PersonaTK2PersonPill")
}

/// Reference-type payload stored on `.tk2FileIcon` runs for TextKit 2 drawing.
final class TK2FileIconAttachment: NSObject {
    let symbol: String
    let tint: UIColor

    init(symbol: String, tint: UIColor) {
        self.symbol = symbol
        self.tint = tint
    }
}

/// Reference-type payload stored on `.tk2PersonPill` runs for TextKit 2 drawing.
final class TK2PersonPillAttachment: NSObject {
    let query: String
    let initial: String
    let avatarImage: UIImage?
    let avatarFill: UIColor
    let avatarInk: UIColor
    let pillFill: UIColor
    let pillStroke: UIColor

    init(
        query: String,
        initial: String,
        avatarImage: UIImage?,
        avatarFill: UIColor,
        avatarInk: UIColor,
        pillFill: UIColor,
        pillStroke: UIColor
    ) {
        self.query = query
        self.initial = initial
        self.avatarImage = avatarImage
        self.avatarFill = avatarFill
        self.avatarInk = avatarInk
        self.pillFill = pillFill
        self.pillStroke = pillStroke
    }
}

/// Builds richly styled `NSAttributedString` instances for pure TextKit 2 `MarkdownTextBlockView`, matching
/// `MarkdownUI.Theme.persona` and `ReplyMetrics` typography while tagging custom decorations and quote highlights.
@MainActor
enum MarkdownAttributedTextBuilder {
    struct Context {
        var look: ReplyText.Look
        var folders: Set<String> = []
        var people: [String: ResolvedPerson] = [:]
        var displayScale: CGFloat = 3
        var origin: APIClient? = nil
    }

    // MARK: - Markdown block builder

    static func buildMarkdown(
        _ markdown: String,
        context: Context,
        comments: [MessageComment] = []
    ) -> NSAttributedString {
        let builder = MarkdownBuilder(context: context)
        builder.parse(markdown)
        let out = builder.finish()
        applyHighlights(comments, to: out)
        return out
    }

    // MARK: - Plain user bubble builder

    static func buildPlain(
        _ text: String,
        ink: Color,
        link: Color,
        linkedWords: AttributedString?,
        icons: [Int: InlineFileIcon],
        design: UIFontDescriptor.SystemDesign,
        traits: UITraitCollection,
        comments: [MessageComment] = []
    ) -> NSAttributedString {
        let look = ReplyText.Look(.plain(ink), design: design, traits: traits)
        let style = NSMutableParagraphStyle()
        style.lineSpacing = look.size * ReplyMetrics.lineSpacing
        style.lineBreakMode = .byWordWrapping

        let out: NSMutableAttributedString
        if let linkedWords {
            out = NSMutableAttributedString()
            let linkColor = UIColor(link)
            let baseColor = UIColor(ink)
            var utf16Cursor = 0
            for run in linkedWords.runs {
                let slice = String(linkedWords[run.range].characters)
                let sliceLen = (slice as NSString).length
                var attrs: [NSAttributedString.Key: Any] = [
                    .font: look.body,
                    .foregroundColor: run.link != nil ? linkColor : baseColor,
                    .paragraphStyle: style,
                    .kern: look.plainKern,
                ]
                if let url = run.link {
                    attrs[.tk2Link] = url
                }
                if run.underlineStyle != nil {
                    attrs[.underlineStyle] = NSUnderlineStyle.single.rawValue
                }
                let runStart = out.length
                out.append(NSAttributedString(string: slice, attributes: attrs))

                // Mark file icon slot if this run starts at a recorded `InlineFileIcon` offset.
                let markLen = PathMarkdown.mark.utf16.count
                if let icon = icons[utf16Cursor], sliceLen >= markLen,
                   slice.hasPrefix(PathMarkdown.mark) {
                    let markRange = NSRange(location: runStart, length: markLen)
                    out.addAttribute(.tk2CopySource, value: "", range: markRange)
                    out.addAttribute(
                        .tk2FileIcon,
                        value: TK2FileIconAttachment(symbol: icon.symbol, tint: UIColor(icon.color)),
                        range: markRange
                    )
                    out.removeAttribute(.underlineStyle, range: markRange)
                }
                utf16Cursor += sliceLen
            }
        } else {
            out = NSMutableAttributedString(string: text, attributes: [
                .font: look.body,
                .foregroundColor: UIColor(ink),
                .paragraphStyle: style,
                .kern: look.plainKern,
            ])
        }

        markRoomCharactersForCopy(out)
        applyHighlights(comments, to: out)
        return out
    }

    // MARK: - Persistent quote highlights

    /// Tags ranges matching active `MessageComment`s with `.tk2QuoteHighlightID` on the exact same `NSAttributedString`
    /// rendered by TextKit 2 so highlights draw and hit-test with zero drift.
    static func applyHighlights(_ comments: [MessageComment], to attributed: NSMutableAttributedString) {
        guard !comments.isEmpty, attributed.length > 0 else { return }
        let full = attributed.string
        for comment in comments {
            guard let anchor = comment.anchor, !anchor.exact.isEmpty else { continue }
            var ranges: [NSRange] = []
            if let direct = anchor.resolve(in: full), direct.length > 0, NSMaxRange(direct) <= attributed.length {
                ranges = [direct]
            } else {
                ranges = anchor.resolveRanges(inBlock: full).filter {
                    $0.length > 0 && NSMaxRange($0) <= attributed.length
                }
            }
            for r in ranges {
                attributed.addAttribute(.tk2QuoteHighlightID, value: comment.id, range: r)
            }
        }
    }

    // MARK: - Clean copy & anchor extraction

    /// Returns clean plain text for `range` with layout-only room characters stripped.
    static func cleanCopyText(_ attributed: NSAttributedString, in range: NSRange? = nil) -> String {
        let target = range ?? NSRange(location: 0, length: attributed.length)
        guard target.location >= 0, target.length > 0, NSMaxRange(target) <= attributed.length else { return "" }
        let sub = attributed.attributedSubstring(from: target)
        let ns = sub.string as NSString
        var out = ""
        sub.enumerateAttribute(.tk2CopySource, in: NSRange(location: 0, length: sub.length)) { value, span, _ in
            if let replacement = value as? String {
                out += replacement
            } else {
                out += ns.substring(with: span)
            }
        }
        return out
    }

    /// Produces a rich attributed copy for `RichClipboard` with `.link` restored and internal TK2 attributes removed.
    static func richCopyAttributed(_ attributed: NSAttributedString, in range: NSRange) -> NSAttributedString? {
        guard range.location >= 0, range.length > 0, NSMaxRange(range) <= attributed.length else { return nil }
        let sub = attributed.attributedSubstring(from: range)
        let copy = NSMutableAttributedString(attributedString: sub)
        let full = NSRange(location: 0, length: copy.length)
        copy.enumerateAttribute(.tk2Link, in: full) { value, span, _ in
            if let url = value as? URL, CodeCopyURL.parse(url) == nil {
                copy.addAttribute(.link, value: url, range: span)
            }
        }
        copy.enumerateAttribute(.tk2CopySource, in: full, options: .reverse) { value, span, _ in
            if let replacement = value as? String {
                copy.replaceCharacters(in: span, with: replacement)
            }
        }
        let cleaned = NSRange(location: 0, length: copy.length)
        for key: NSAttributedString.Key in [
            .tk2InlineCode, .tk2QuoteBlock, .tk2Rule, .tk2Link,
            .tk2QuoteHighlightID, .tk2CopySource, .tk2ListMarker,
            .tk2FileIcon, .tk2PersonPill,
        ] {
            copy.removeAttribute(key, range: cleaned)
        }
        return copy.length > 0 ? copy : nil
    }

    /// Marks layout-only room characters (`InlineCodeGap.thin`, `PathMarkdown.mark`, `PersonRefs.pillMark`)
    /// so they keep their visual advance during rendering but copy as empty string.
    static func markRoomCharactersForCopy(_ s: NSMutableAttributedString) {
        let text = s.mutableString
        for mark in [PersonRefs.pillMark, PathMarkdown.mark, String(InlineCodeGap.thin)] {
            var r = text.range(of: mark)
            while r.location != NSNotFound {
                s.addAttribute(.tk2CopySource, value: "", range: r)
                let next = NSMaxRange(r)
                r = next < text.length
                    ? text.range(of: mark, range: NSRange(location: next, length: text.length - next))
                    : NSRange(location: NSNotFound, length: 0)
            }
        }
    }

    // MARK: - Internal Markdown-to-NSAttributedString parser

    private struct BlockMeta {
        var top: CGFloat = 0
        var bottom: CGFloat = ReplyMetrics.paragraphBottom
        var pad: CGFloat = 0
    }

    private struct LineEntry {
        var text: NSMutableAttributedString
        var block: Int?
        var style = NSMutableParagraphStyle()
        var isListItemStart = false
    }

    private enum OpenState {
        case paragraph
        case list
        case quote(id: Int)
    }

    private final class MarkdownBuilder {
        let context: Context
        var look: ReplyText.Look { context.look }
        var lines: [LineEntry] = []
        var blocks: [BlockMeta] = []
        var open: OpenState?
        var levels: [(markerIndent: Int, textIndent: CGFloat)] = []
        var afterBlank = false
        var nextQuoteID = 1

        init(context: Context) {
            self.context = context
        }

        private var markerWidth: CGFloat { ReplyMetrics.markerRoom(of: look.size) }
        private var markerGap: CGFloat { ReplyMetrics.markerGap }

        func parse(_ markdown: String) {
            let source = markdown.components(separatedBy: "\n")
            for raw in source {
                let trimmed = raw.trimmingCharacters(in: .whitespaces)
                if trimmed.isEmpty {
                    handleBlank()
                    continue
                }
                defer { afterBlank = false }
                let indent = MarkdownBlockSplitter.leadingSpaces(raw)
                let deep = indent >= 4

                // Horizontal rule
                if !deep, MarkdownBlockSplitter.isHorizontalRule(trimmed) {
                    blocks.append(BlockMeta(top: Theme.Space.m, bottom: Theme.Space.m))
                    let ruleLine = NSMutableAttributedString(
                        string: " ",
                        attributes: [
                            .font: UIFont.systemFont(ofSize: 4),
                            .foregroundColor: UIColor.clear,
                            .tk2Rule: true,
                            .tk2CopySource: "---",
                        ]
                    )
                    add(ruleLine, in: blocks.count - 1)
                    open = nil
                    levels = []
                    continue
                }

                // ATX Heading
                if !deep, let level = MarkdownBlockSplitter.atxHeadingLevel(trimmed) {
                    let rest = trimmed.dropFirst(level).trimmingCharacters(in: .whitespaces)
                    let m = MarkdownBlockSplitter.headingMargins(level)
                    blocks.append(BlockMeta(top: m.top, bottom: m.bottom))
                    let font: UIFont = switch level {
                    case 1: look.weight(look.body.withSize(ReplyMetrics.points(ReplyMetrics.heading1.size, of: look.size)), .bold)
                    case 2, 3: look.weight(look.body, .semibold)
                    default: look.weight(look.body.withSize(ReplyMetrics.points(ReplyMetrics.heading4.size, of: look.size)), .semibold)
                    }
                    let headingLevel: Theme.Level = level == 1 ? .title : (level <= 3 ? .heading : .secondary)
                    let headingColor: UIColor? = level > 3 ? look.secondaryInk : nil
                    add(inline(rest, font: font, color: headingColor, tracking: headingLevel), in: blocks.count - 1)
                    open = nil
                    levels = []
                    continue
                }

                // Ordinary short blockquote
                if !deep, trimmed.hasPrefix(">") {
                    var rest = trimmed.dropFirst()
                    if rest.first == " " { rest = rest.dropFirst() }
                    let qid: Int
                    if case .quote(let existing) = open {
                        qid = existing
                    } else {
                        qid = nextQuoteID
                        nextQuoteID += 1
                        blocks.append(BlockMeta(top: Theme.Space.xs, bottom: ReplyMetrics.paragraphBottom, pad: Theme.Space.s))
                        open = .quote(id: qid)
                        levels = []
                    }
                    let line = inline(String(rest), font: look.body, color: .secondaryLabel)
                    line.addAttribute(.tk2QuoteBlock, value: NSNumber(value: qid), range: NSRange(location: 0, length: line.length))
                    let lead = Theme.Size.bar + Theme.Space.m
                    add(line, in: blocks.count - 1, lineSpacing: true) { s in
                        s.firstLineHeadIndent = lead
                        s.headIndent = lead
                        s.tailIndent = -Theme.Space.m
                    }
                    continue
                }

                // List items (ordered / unordered / nested)
                let inList: Bool = if case .list = open { true } else { false }
                if let (marker, body) = parseListItem(trimmed), inList || !deep {
                    addListItem(marker: marker, body: body, indent: indent)
                    continue
                }

                if inList, !afterBlank || indent > (levels.last?.markerIndent ?? 0) {
                    let at = levels.last?.textIndent ?? 0
                    add(inline(trimmed, font: look.body), in: blocks.count - 1, lineSpacing: true) { s in
                        s.firstLineHeadIndent = at
                        s.headIndent = at
                    }
                    continue
                }

                // Paragraph line (soft line breaks preserved as newlines, matching `.markdownSoftBreakMode(.lineBreak)`).
                if case .paragraph = open, !afterBlank {
                    // Continue current paragraph block
                } else {
                    blocks.append(BlockMeta())
                    open = .paragraph
                    levels = []
                }
                add(inline(trimmed, font: look.body), in: blocks.count - 1, lineSpacing: true)
            }
        }

        private func handleBlank() {
            if case .list = open {
                // Keep list open in case another item or indented continuation follows.
            } else {
                open = nil
            }
            afterBlank = true
            lines.append(LineEntry(text: NSMutableAttributedString(string: ""), block: nil))
        }

        private func addListItem(marker: String, body: String, indent: Int) {
            if case .list = open {
                while let last = levels.last, indent < last.markerIndent, levels.count > 1 {
                    levels.removeLast()
                }
                if let last = levels.last, indent > last.markerIndent + 1 {
                    levels.append((indent, last.textIndent + markerWidth + markerGap))
                } else if levels.isEmpty {
                    levels = [(indent, markerWidth + markerGap)]
                }
            } else {
                blocks.append(BlockMeta())
                open = .list
                levels = [(indent, markerWidth + markerGap)]
            }

            let level = levels.count - 1
            let start = levels[level].textIndent - markerWidth - markerGap
            let isOrdered = marker.first?.isNumber == true
            let shown = isOrdered ? marker : ["•", "◦", "▪"][min(level, 2)]
            let markerFont = isOrdered ? look.body : UIFont.systemFont(ofSize: look.size, weight: .bold)
            let markerWidthMeasured = (shown as NSString).size(withAttributes: [.font: markerFont]).width

            let line = NSMutableAttributedString(
                string: shown + "\t",
                attributes: [
                    .font: markerFont,
                    .foregroundColor: look.color,
                    .tk2ListMarker: true,
                ]
            )
            line.append(inline(body, font: look.body))
            let textAt = levels[level].textIndent
            add(line, in: blocks.count - 1, lineSpacing: true, isListItemStart: true) { s in
                s.firstLineHeadIndent = max(start + self.markerWidth - markerWidthMeasured, start)
                s.headIndent = textAt
                s.tabStops = [NSTextTab(textAlignment: .left, location: textAt)]
                s.defaultTabInterval = textAt
            }
        }

        private func add(
            _ text: NSAttributedString,
            in block: Int,
            lineSpacing: Bool = false,
            isListItemStart: Bool = false,
            configure: (NSMutableParagraphStyle) -> Void = { _ in }
        ) {
            var entry = LineEntry(
                text: NSMutableAttributedString(attributedString: text),
                block: block,
                isListItemStart: isListItemStart
            )
            entry.style.lineBreakMode = .byWordWrapping
            if lineSpacing {
                entry.style.lineSpacing = look.size * ReplyMetrics.lineSpacing
            }
            configure(entry.style)
            lines.append(entry)
        }

        func finish() -> NSMutableAttributedString {
            // Drop blank spacer lines and compute exact inter-block paragraphSpacing directly on real lines.
            let real = lines.filter { $0.block != nil }
            guard !real.isEmpty else { return NSMutableAttributedString() }

            var resolved = real
            for k in resolved.indices {
                let b = blocks[resolved[k].block!]
                if k == 0, b.pad > 0 {
                    resolved[k].style.paragraphSpacingBefore = b.pad
                }
                guard k + 1 < resolved.count else {
                    if b.pad > 0 {
                        resolved[k].style.paragraphSpacing = b.pad
                    }
                    continue
                }
                let next = resolved[k + 1]
                let nb = blocks[next.block!]
                if next.block == resolved[k].block {
                    resolved[k].style.paragraphSpacing = next.isListItemStart ? look.size * ReplyMetrics.itemTop : 0
                } else {
                    let gap = max(b.bottom, nb.top) + b.pad + nb.pad
                    resolved[k].style.paragraphSpacing = max(0, gap - resolved[k].style.lineSpacing)
                }
            }

            let out = NSMutableAttributedString()
            for (idx, line) in resolved.enumerated() {
                let chunk = line.text
                if idx < resolved.count - 1 {
                    var newlineAttrs: [NSAttributedString.Key: Any] = [.font: look.body]
                    if chunk.length > 0 {
                        let tail = chunk.attributes(at: chunk.length - 1, effectiveRange: nil)
                        if let f = tail[.font] { newlineAttrs[.font] = f }
                        if let q = tail[.tk2QuoteBlock], resolved[idx + 1].block == line.block {
                            newlineAttrs[.tk2QuoteBlock] = q
                        }
                    }
                    chunk.append(NSAttributedString(string: "\n", attributes: newlineAttrs))
                }
                chunk.addAttribute(.paragraphStyle, value: line.style, range: NSRange(location: 0, length: chunk.length))
                out.append(chunk)
            }

            MarkdownAttributedTextBuilder.markRoomCharactersForCopy(out)
            return out
        }

        private func inline(
            _ text: String,
            font: UIFont,
            color: UIColor? = nil,
            tracking level: Theme.Level? = .body
        ) -> NSMutableAttributedString {
            let baseColor = color ?? look.color
            let kernValue = level.map { look.tracking($0) } ?? 0
            guard !text.isEmpty else { return NSMutableAttributedString() }
            guard let parsed = try? AttributedString(
                markdown: SingleTildeEscape.apply(text),
                options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)
            ) else {
                return NSMutableAttributedString(string: text, attributes: [
                    .font: font,
                    .foregroundColor: baseColor,
                    .kern: kernValue,
                ])
            }

            let out = NSMutableAttributedString()
            for run in parsed.runs {
                let slice = String(parsed[run.range].characters)
                guard !slice.isEmpty else { continue }
                let intent = run.inlinePresentationIntent ?? []
                let isCode = intent.contains(.code) || (run.link.flatMap(CodeCopyURL.parse) != nil)
                var f = font
                var attrs: [NSAttributedString.Key: Any] = [
                    .foregroundColor: baseColor,
                    .kern: isCode ? 0 : kernValue,
                ]

                if isCode {
                    f = look.inlineCode.withSize(ReplyMetrics.points(ReplyMetrics.inlineCode, of: font.pointSize))
                    if baseColor == look.color {
                        attrs[.foregroundColor] = look.codeInk
                    }
                    attrs[.tk2InlineCode] = true
                }
                if intent.contains(.stronglyEmphasized) {
                    f = look.weight(f, .semibold)
                }
                if intent.contains(.emphasized),
                   let italicDesc = f.fontDescriptor.withSymbolicTraits(f.fontDescriptor.symbolicTraits.union(.traitItalic)) {
                    f = UIFont(descriptor: italicDesc, size: 0)
                }
                if intent.contains(.strikethrough) {
                    attrs[.strikethroughStyle] = NSUnderlineStyle.single.rawValue
                }

                let runStart = out.length
                if let url = run.link {
                    attrs[.tk2Link] = url
                    if CodeCopyURL.parse(url) != nil {
                        // Code copy span: keeps inline code styling (already applied above).
                    } else if let query = PersonPillURL.parse(url),
                              let person = context.people[query],
                              slice.hasPrefix(PersonRefs.pillMark) {
                        attrs[.foregroundColor] = UIColor.label
                        let avatar = PersonPillAvatarCache.shared.image(
                            for: person.avatarURL,
                            displayScale: context.displayScale,
                            origin: context.origin
                        )
                        let pillModel = InlinePersonPill(person: person, avatarImage: avatar)
                        let attachment = TK2PersonPillAttachment(
                            query: query,
                            initial: pillModel.initial,
                            avatarImage: pillModel.avatarImage,
                            avatarFill: UIColor(pillModel.avatarFill),
                            avatarInk: UIColor(pillModel.avatarInk ?? .primary),
                            pillFill: UIColor(pillModel.pillFill),
                            pillStroke: UIColor(pillModel.pillStroke)
                        )
                        attrs[.tk2PersonPill] = attachment
                    } else {
                        attrs[.foregroundColor] = look.link
                    }
                }

                attrs[.font] = f
                out.append(NSAttributedString(string: slice, attributes: attrs))

                // Attach inline file icon metadata onto the leading `PathMarkdown.mark` slot when present.
                if let url = run.link,
                   let path = PathLinkURL.parse(url)?.path ?? PathLinkURL.local(url)?.path,
                   slice.hasPrefix(PathMarkdown.mark) {
                    let markLen = PathMarkdown.mark.utf16.count
                    let markRange = NSRange(location: runStart, length: markLen)
                    let icon = InlineFileIcon(path, folder: context.folders.contains(path), link: Theme.accent)
                    out.addAttribute(
                        .tk2FileIcon,
                        value: TK2FileIconAttachment(symbol: icon.symbol, tint: UIColor(icon.color)),
                        range: markRange
                    )
                    out.addAttribute(.tk2CopySource, value: "", range: markRange)
                }
            }
            return out
        }

        private func parseListItem(_ trimmed: String) -> (marker: String, body: String)? {
            if let c = trimmed.first, "-*+".contains(c), trimmed.dropFirst().first == " " {
                return (String(c), String(trimmed.dropFirst(2)))
            }
            let digits = trimmed.prefix { $0.isASCII && $0.isNumber }
            guard (1...9).contains(digits.count) else { return nil }
            let rest = trimmed.dropFirst(digits.count)
            guard let mark = rest.first, mark == "." || mark == ")", rest.dropFirst().first == " " else { return nil }
            return (String(trimmed.prefix(digits.count + 1)), String(rest.dropFirst(2)))
        }
    }
}
#endif
