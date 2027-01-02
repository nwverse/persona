import Foundation

/// Where an inline message comment points inside a transcript message, so the annotated span stays highlighted in place
/// and tapping its composer chip can jump back to the message. Optional on `MessageComment` for full backward
/// compatibility with existing drafts and sent comment blocks.
nonisolated struct TextAnchor: Codable, Hashable, Sendable {
    var itemID: String
    var partIndex: Int?
    var version: Int = 1
    var utf16Start: Int
    var utf16Length: Int
    var before: String = ""
    var exact: String
}

nonisolated extension TextAnchor {
    /// Maximum UTF-16 units of preceding context stored in `before` for resilient re-anchoring.
    static let maxBeforeUnits = 24

    /// Captures a `TextAnchor` for `utf16Range` inside `text` (already cleaned of layout-only room characters).
    static func capture(
        itemID: String,
        partIndex: Int? = nil,
        in text: String,
        utf16Range: NSRange,
        version: Int = 1
    ) -> TextAnchor? {
        guard !itemID.isEmpty, utf16Range.location >= 0, utf16Range.length > 0 else { return nil }
        let ns = text as NSString
        guard NSMaxRange(utf16Range) <= ns.length else { return nil }
        let rawExact = ns.substring(with: utf16Range)
        let exact = rawExact.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !exact.isEmpty else { return nil }

        // Adjust start/length to match trimmed `exact` so leading/trailing whitespace does not skew offsets.
        var start = utf16Range.location
        var length = utf16Range.length
        let inner = (rawExact as NSString).range(of: exact)
        if inner.location != NSNotFound {
            start += inner.location
            length = inner.length
        }

        let beforeLen = min(start, maxBeforeUnits)
        var beforeStart = start - beforeLen
        if beforeStart > 0, beforeStart < ns.length,
           UTF16.isTrailSurrogate(ns.character(at: beforeStart)) {
            beforeStart += 1
        }
        let before = ns.substring(with: NSRange(location: beforeStart, length: max(0, start - beforeStart)))
        return TextAnchor(
            itemID: itemID,
            partIndex: partIndex,
            version: version,
            utf16Start: start,
            utf16Length: length,
            before: before,
            exact: exact
        )
    }

    /// Resolves this anchor inside a complete message text using the stored UTF-16 offset first, then falling back to
    /// `before + exact` context matching and nearest-offset matching.
    func resolve(in fullText: String) -> NSRange? {
        guard !exact.isEmpty, !fullText.isEmpty else { return nil }
        let (clean, map) = Self.cleanWithIndexMap(fullText)
        let cleanNS = clean as NSString
        let cleanExact = Self.cleanString(exact)
        guard !cleanExact.isEmpty else { return nil }
        let exactLen = (cleanExact as NSString).length

        // 1. Direct UTF-16 offset match.
        if utf16Start >= 0, utf16Start + exactLen <= cleanNS.length {
            let direct = NSRange(location: utf16Start, length: exactLen)
            if cleanNS.substring(with: direct) == cleanExact {
                return Self.mapBack(direct, using: map, originalLength: (fullText as NSString).length)
            }
        }

        // 2. Context-assisted search (`before` suffix match, then nearest to `utf16Start`).
        let hits = Self.allOccurrences(of: cleanExact, in: cleanNS)
        guard !hits.isEmpty else { return nil }
        let cleanBefore = Self.cleanString(before)
        if !cleanBefore.isEmpty {
            let scored = hits.map { hit -> (range: NSRange, score: Int, distance: Int) in
                let score = Self.beforeMatchScore(before: cleanBefore, in: cleanNS, at: hit.location)
                return (hit, score, abs(hit.location - utf16Start))
            }
            if let best = scored.max(by: { a, b in
                if a.score != b.score { return a.score < b.score }
                return a.distance > b.distance
            }), best.score > 0 {
                return Self.mapBack(best.range, using: map, originalLength: (fullText as NSString).length)
            }
        }

        // 3. Nearest occurrence to stored `utf16Start`.
        let nearest = hits.min(by: { abs($0.location - utf16Start) < abs($1.location - utf16Start) })!
        return Self.mapBack(nearest, using: map, originalLength: (fullText as NSString).length)
    }

    /// Resolves highlight UTF-16 ranges inside a single rendered text block (such as one MarkdownUI paragraph or heading,
    /// or a plain user bubble). Disambiguates repeated words across blocks using `before` context so only the intended
    /// block highlights, and supports multi-paragraph selections split across blocks.
    func resolveRanges(inBlock blockText: String) -> [NSRange] {
        guard !exact.isEmpty, !blockText.isEmpty else { return [] }
        let (clean, map) = Self.cleanWithIndexMap(blockText)
        let cleanNS = clean as NSString
        let origLen = (blockText as NSString).length
        let cleanExact = Self.cleanString(exact)
        guard !cleanExact.isEmpty else { return [] }
        let cleanBefore = Self.cleanString(before)

        // Single-block selection (no internal newline, or the whole multi-line exact is inside this block).
        // Strip a leading `ReplyText` list marker (`•\t`, `◦\t`, `▪\t`, `1.\t`) when matching against a MarkdownUI
        // list-item block whose `DrawnWords.text` excludes the bullet/number icon.
        let needle = Self.stripLeadingListMarker(cleanExact)
        let hits = Self.allOccurrences(of: needle, in: cleanNS)
        if !hits.isEmpty {
            let rawBeforeTail = cleanBefore.components(separatedBy: "\n").last ?? ""
            let beforeTail = Self.stripLeadingListMarker(rawBeforeTail)
            if !beforeTail.isEmpty {
                // Disambiguate using text immediately preceding the selection within the same paragraph.
                let minRequired = min((beforeTail as NSString).length, 3)
                var best: (range: NSRange, score: Int, distance: Int)?
                for hit in hits {
                    let score = Self.beforeMatchScore(before: beforeTail, in: cleanNS, at: hit.location)
                    let fullLinePrefix = hit.location > 0 && score == hit.location
                    guard score >= minRequired || fullLinePrefix else { continue }
                    let dist = abs(hit.location - utf16Start)
                    if let cur = best {
                        if score > cur.score || (score == cur.score && dist < cur.distance) {
                            best = (hit, score, dist)
                        }
                    } else {
                        best = (hit, score, dist)
                    }
                }
                if let best {
                    return [Self.mapBack(best.range, using: map, originalLength: origLen)]
                }
                // Check direct offset fallback when this block IS the entire message (e.g. minor formatting drift in `before`).
                let exactLen = (needle as NSString).length
                if utf16Start >= 0, utf16Start + exactLen <= cleanNS.length,
                   cleanNS.substring(with: NSRange(location: utf16Start, length: exactLen)) == needle {
                    return [Self.mapBack(NSRange(location: utf16Start, length: exactLen), using: map, originalLength: origLen)]
                }
                return []
            }

            // `beforeTail` is empty: selection started at the beginning of the message, a list item, or right after `\n`.
            if cleanBefore.isEmpty || rawBeforeTail != beforeTail {
                if let zeroHit = hits.first(where: { $0.location == 0 }) {
                    return [Self.mapBack(zeroHit, using: map, originalLength: origLen)]
                }
            } else {
                // Selection began at the start of a line/paragraph after `\n`.
                if let lineStartHit = hits.first(where: { hit in
                    hit.location == 0 || cleanNS.character(at: hit.location - 1) == 0x0A
                }) {
                    return [Self.mapBack(lineStartHit, using: map, originalLength: origLen)]
                }
            }
            let nearest = hits.min(by: { abs($0.location - utf16Start) < abs($1.location - utf16Start) })!
            return [Self.mapBack(nearest, using: map, originalLength: origLen)]
        }

        // Cross-block multi-line selection: match individual non-empty line segments against this block.
        guard cleanExact.contains("\n") else { return [] }
        let segments = cleanExact
            .components(separatedBy: "\n")
            .map { Self.stripLeadingListMarker($0.trimmingCharacters(in: .whitespaces)) }
            .filter { !$0.isEmpty }
        guard segments.count > 1 else { return [] }

        var matched: [NSRange] = []
        let beforeTail = Self.stripLeadingListMarker(cleanBefore.components(separatedBy: "\n").last ?? "")
        for (idx, seg) in segments.enumerated() {
            let segHits = Self.allOccurrences(of: seg, in: cleanNS)
            guard !segHits.isEmpty else { continue }
            if idx == 0 {
                // First segment must sit at the end of this block or match `beforeTail`.
                if let hit = segHits.first(where: { NSMaxRange($0) == cleanNS.length
                    || (!beforeTail.isEmpty && Self.beforeMatchScore(before: beforeTail, in: cleanNS, at: $0.location) >= min((beforeTail as NSString).length, 3)) }) {
                    matched.append(Self.mapBack(hit, using: map, originalLength: origLen))
                }
            } else if idx == segments.count - 1 {
                // Last segment must sit at the start of this block.
                if let hit = segHits.first(where: { $0.location == 0 }) {
                    matched.append(Self.mapBack(hit, using: map, originalLength: origLen))
                }
            } else {
                // Interior paragraph fully covered by the selection.
                if clean.trimmingCharacters(in: .whitespaces) == seg, let hit = segHits.first {
                    matched.append(Self.mapBack(hit, using: map, originalLength: origLen))
                }
            }
        }
        return matched
    }

    /// Strips a leading `ReplyText` list marker (`•\t`, `◦\t`, `▪\t`, or `1.\t` / `1)\t`) so anchors captured from
    /// `LiftUITextView` match MarkdownUI list-item blocks whose `DrawnWords.text` excludes the bullet/number icon.
    private static func stripLeadingListMarker(_ s: String) -> String {
        guard let tab = s.firstIndex(of: "\t") else { return s }
        let prefix = s[..<tab]
        if prefix == "•" || prefix == "◦" || prefix == "▪" {
            return String(s[s.index(after: tab)...])
        }
        if prefix.count >= 2, (prefix.last == "." || prefix.last == ")"),
           prefix.dropLast().allSatisfy({ $0.isASCII && $0.isNumber }) {
            return String(s[s.index(after: tab)...])
        }
        return s
    }

    /// Strips layout-only room markers (`InlineCodeGap.thin` `\u{2009}`, legacy `\u{200A}`, `PersonRefs.pillMark`
    /// `\u{2007}\u{2007}\u{2060}`, `PathMarkdown.mark` `\u{2007}\u{2007}`, and legacy `\u{2000}\u{2006}`) while
    /// preserving a UTF-16 index mapping back to the original string.
    private static func cleanWithIndexMap(_ s: String) -> (clean: String, map: [Int]) {
        let units = Array(s.utf16)
        var out: [UInt16] = []
        var map: [Int] = []
        out.reserveCapacity(units.count)
        map.reserveCapacity(units.count)
        var i = 0
        while i < units.count {
            let u = units[i]
            // InlineCodeGap.thin (\u{2009}) and legacy hair space (\u{200A}).
            if u == 0x2009 || u == 0x200A {
                i += 1
                continue
            }
            // PersonRefs.pillMark (\u{2007}\u{2007}\u{2060}) and PathMarkdown.mark (\u{2007}\u{2007}).
            if u == 0x2007, i + 1 < units.count, units[i + 1] == 0x2007 {
                if i + 2 < units.count, units[i + 2] == 0x2060 {
                    i += 3
                } else {
                    i += 2
                }
                continue
            }
            // Legacy file-icon mark (\u{2000}\u{2006}).
            if u == 0x2000, i + 1 < units.count, units[i + 1] == 0x2006 {
                i += 2
                continue
            }
            out.append(u)
            map.append(i)
            i += 1
        }
        return (String(decoding: out, as: UTF16.self), map)
    }

    private static func cleanString(_ s: String) -> String {
        cleanWithIndexMap(s).clean
    }

    private static func mapBack(_ range: NSRange, using map: [Int], originalLength: Int) -> NSRange {
        guard range.length > 0, range.location >= 0, NSMaxRange(range) <= map.count else {
            return NSRange(location: 0, length: 0)
        }
        let start = map[range.location]
        let last = map[NSMaxRange(range) - 1]
        let end = min(last + 1, originalLength)
        return NSRange(location: start, length: max(0, end - start))
    }

    private static func allOccurrences(of needle: String, in haystack: NSString) -> [NSRange] {
        var out: [NSRange] = []
        var search = NSRange(location: 0, length: haystack.length)
        while search.length > 0 {
            let found = haystack.range(of: needle, options: [], range: search)
            guard found.location != NSNotFound else { break }
            out.append(found)
            let next = found.location + max(1, found.length)
            search = NSRange(location: next, length: max(0, haystack.length - next))
        }
        return out
    }

    /// Counts how many trailing UTF-16 units of `before` match immediately before `location` in `text`.
    private static func beforeMatchScore(before: String, in text: NSString, at location: Int) -> Int {
        let bNS = before as NSString
        let maxCheck = min(bNS.length, location)
        guard maxCheck > 0 else { return 0 }
        var matched = 0
        while matched < maxCheck {
            let bChar = bNS.character(at: bNS.length - 1 - matched)
            let tChar = text.character(at: location - 1 - matched)
            if bChar != tChar { break }
            matched += 1
        }
        return matched
    }
}

/// Resolves and merges highlight UTF-16 ranges for all anchored comments touching a text block.
nonisolated enum InlineCommentHighlight {
    static func ranges(for anchors: [TextAnchor], in blockText: String) -> [NSRange] {
        guard !anchors.isEmpty, !blockText.isEmpty else { return [] }
        var raw: [NSRange] = []
        for anchor in anchors {
            raw.append(contentsOf: anchor.resolveRanges(inBlock: blockText))
        }
        guard !raw.isEmpty else { return [] }
        let sorted = raw.filter { $0.length > 0 }.sorted {
            if $0.location != $1.location { return $0.location < $1.location }
            return $0.length < $1.length
        }
        var merged: [NSRange] = []
        for r in sorted {
            if let last = merged.last, r.location <= NSMaxRange(last) {
                merged[merged.count - 1] = NSUnionRange(last, r)
            } else {
                merged.append(r)
            }
        }
        return merged
    }
}

/// A comment that leads a message as a `> ` block (docs/protocol/protocol.md「Quote and comment blocks at the start of
/// messages」, the web's `lib/comments.ts` and `lib/drafts.ts`): the words picked in a message, lines of a file or a diff
/// (a review, #151), or an element of a dev server's page (#150), each with the reader's note. The blocks are text the
/// agent reads; written and read back here exactly as the web does, checked by both against spec/fixtures/comments.
nonisolated struct MessageComment: Codable, Sendable, Identifiable {
    /// What a code comment's diff shows (`Diff:`): the staged or unstaged changes, one commit, or what a review compares
    /// the files on disk with.
    enum Diff: Codable, Hashable, Sendable {
        case staged, unstaged, uncommitted
        /// A commit, by its hash (written as its first 8 characters).
        case commit(String)
        /// A review of the branch since it left the default branch, or of everything since a commit.
        case branchSince(String), since(String)
    }

    /// The lines a code comment is about.
    struct Code: Codable, Hashable, Sendable {
        /// The path the agent reads: relative to the session's folder when inside it.
        var file: String
        var from: Int
        var to: Int
        /// The numbers are the old file's (only removed lines picked).
        var old = false
        var diff: Diff?
        /// The fence's language: the file's extension, `diff` for a diff's lines.
        var lang: String?
        /// Lines left out after the first `MessageComments.maxCodeLines`.
        var omitted = 0
    }

    /// The element of a page an element comment is about.
    struct Element: Codable, Hashable, Sendable {
        var url: String
        var selector: String
        /// The component that drew it and where its code is, when the dev build says.
        var component: String?
        var source: String?
        /// Its visible text.
        var text: String?
        var omitted = 0
    }

    var id = UUID()
    /// The picked words, the code lines, or the element's HTML.
    var quoted: String
    var note: String
    var code: Code?
    var element: Element?
    /// Where the picked words sit in the source message (nil for legacy drafts, code/element comments, and parsed blocks).
    var anchor: TextAnchor? = nil
}

nonisolated extension MessageComment: Hashable {
    /// The same comment whatever card it sits on.
    static func == (a: Self, b: Self) -> Bool {
        a.quoted == b.quoted && a.note == b.note && a.code == b.code && a.element == b.element && a.anchor == b.anchor
    }

    func hash(into h: inout Hasher) {
        h.combine(quoted)
        h.combine(note)
        h.combine(code)
        h.combine(element)
        h.combine(anchor)
    }
}

nonisolated enum MessageComments {
    /// A note is cut at this many UTF-16 units (the web's characters).
    static let maxNote = 4000
    /// At most this many lines of code go with a code comment; the rest is counted, not sent.
    static let maxCodeLines = 60

    // MARK: Writing

    /// The message as sent with its comments: their blocks, a blank line, then what was typed (just the blocks when
    /// nothing was). The web's `withQuoteBlock` for comments.
    static func message(_ comments: [MessageComment], text: String) -> String {
        let blocks = quoted(comments)
        guard !blocks.isEmpty else { return text }
        let lead = blocks.joined(separator: "\n\n")
        return text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? lead : lead + "\n\n" + text
    }

    /// Each comment's block with `> ` in front of every line, numbered from 1.
    static func quoted(_ comments: [MessageComment]) -> [String] {
        comments.enumerated().map { i, c in
            let lines = block(c, number: i + 1).components(separatedBy: "\n").map { "> " + $0 }
            return trimEnd(lines.joined(separator: "\n"))
        }
    }

    /// The comment as the block the agent reads (before the `> ` marks): its number, where, the words or code, the note.
    static func block(_ c: MessageComment, number n: Int) -> String {
        let note = clamp(c.note).trimmingCharacters(in: .whitespacesAndNewlines)
        var out: [String] = []
        let shown = c.quoted.components(separatedBy: "\n").count
        if let e = c.element {
            out += ["Element comment \(n)", "Page: \(e.url)", "Element: \(e.selector)"] // i18n-ignore: read by the agent
            if let component = e.component, !component.isEmpty {
                out.append("Component: \(component)" + (e.source.map { $0.isEmpty ? "" : " (\($0))" } ?? ""))
            } else if let source = e.source, !source.isEmpty {
                out.append("Source: \(source)")
            }
            if let text = e.text, !text.isEmpty { out.append("Text: " + text.replacing(/\s+/, with: " ")) }
            if e.omitted > 0 { out.append("Truncated: the first \(shown) of \(shown + e.omitted) lines") }
            let f = fence(for: c.quoted)
            out += [f + "html", c.quoted, f]
        } else if let s = c.code {
            out += ["Code comment \(n)", "File: \(s.file):\(range(s.from, s.to))"]
            if s.old { out.append("Side: old") }
            if let d = s.diff { out.append("Diff: \(label(d))") }
            if s.omitted > 0 { out.append("Truncated: the first \(shown) of \(shown + s.omitted) lines") }
            let f = fence(for: c.quoted)
            out += [f + (s.lang ?? ""), c.quoted, f]
        } else {
            let title = c.anchor != nil ? "Quote \(n)" : "Comment \(n)"
            out += [title, "Selected text:"] + c.quoted.components(separatedBy: "\n").map { "> " + $0 }
        }
        if !note.isEmpty { out += ["", note] }
        return out.joined(separator: "\n")
    }

    /// A fence the code cannot close: longer than any run of backticks in it, at least three.
    static func fence(for code: String) -> String {
        let run = code.matches(of: /`+/).map(\.output.count).max() ?? 0
        return String(repeating: "`", count: max(3, run + 1))
    }

    /// The note cut to `maxNote` UTF-16 units, never in the middle of a surrogate pair.
    static func clamp(_ s: String) -> String {
        let units = Array(s.utf16)
        guard units.count > maxNote else { return s }
        var cut = Array(units.prefix(maxNote))
        if let last = cut.last, UTF16.isLeadSurrogate(last) { cut.removeLast() }
        return String(decoding: cut, as: UTF16.self)
    }

    /// `12` or `12-14`.
    static func range(_ from: Int, _ to: Int) -> String { from == to ? "\(from)" : "\(from)-\(to)" }

    /// A `Diff:` line's value.
    static func label(_ d: MessageComment.Diff) -> String {
        switch d {
        case .staged: "staged"
        case .unstaged: "unstaged"
        case .uncommitted: "uncommitted"
        case .commit(let sha): "commit \(sha.prefix(8))"
        case .branchSince(let base): "branch since \(base)"
        case .since(let base): "since \(base)"
        }
    }

    /// A `Diff:` line's value read back.
    static func diff(_ v: String) -> MessageComment.Diff? {
        guard let m = v.trimmingCharacters(in: .whitespacesAndNewlines)
            .wholeMatch(of: /(staged|unstaged|uncommitted|commit ([0-9a-f]+)|(branch since|since) ([0-9a-f]+))/) else { return nil }
        if let sha = m.output.2 { return .commit(String(sha)) }
        if let kind = m.output.3, let base = m.output.4 { return kind == "since" ? .since(String(base)) : .branchSince(String(base)) }
        switch m.output.1 {
        case "staged": return .staged
        case "unstaged": return .unstaged
        default: return .uncommitted
        }
    }

    // MARK: Reading back

    /// A message's leading blocks: the first `> ` block when it is not a comment (a plain quote), the comment blocks,
    /// and what follows them; nil when the message does not start with a `> ` block. The web's `splitQuotes` and
    /// `parseQuotes`: a block after the first is taken only when it is a comment.
    struct Split: Equatable {
        var quote: String?
        var comments: [MessageComment]
        var rest: String
    }

    static func split(_ text: String) -> Split? {
        guard let first = splitQuote(text) else { return nil }
        var blocks = [first.quote]
        var rest = first.rest
        while let next = splitQuote(rest), isHead(next.quote.components(separatedBy: "\n")[0]) {
            blocks.append(next.quote)
            rest = next.rest
        }
        var quote: String?
        var comments: [MessageComment] = []
        for (i, b) in blocks.enumerated() {
            if isHead(b.components(separatedBy: "\n")[0]), let c = parse(b) {
                comments.append(c)
            } else if i == 0 {
                quote = b
            }
        }
        return Split(quote: quote, comments: comments, rest: rest)
    }

    /// A message that starts with a `> ` block: the block's words (marks taken off) and what follows.
    static func splitQuote(_ text: String) -> (quote: String, rest: String)? {
        var t = Substring(text)
        if let lead = t.prefixMatch(of: /\s*\n/) { t = t[lead.range.upperBound...] }
        let lines = t.components(separatedBy: "\n")
        var n = 0
        while n < lines.count, lines[n].prefixMatch(of: /\ {0,3}>/) != nil { n += 1 }
        guard n > 0 else { return nil }
        let quote = lines[..<n].map { $0.replacing(/^\ {0,3}>\ ?/, with: "") }.joined(separator: "\n")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !quote.isEmpty else { return nil }
        return (quote, lines[n...].joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines))
    }

    /// `Comment 2`, `Quote 2`, `Code comment 1`, `Element comment 3`.
    static func isHead(_ line: String) -> Bool { head(line) != nil }

    private static func head(_ line: String) -> (kind: Substring, number: Substring)? {
        guard let m = line.trimmingCharacters(in: .whitespacesAndNewlines).wholeMatch(of: /(Code comment|Element comment|Comment|Quote) (\d+)/) else { return nil }
        return (m.output.1, m.output.2)
    }

    /// A comment block read back (an edited message, a sent bubble); nil when it is not one.
    static func parse(_ block: String) -> MessageComment? {
        let lines = block.components(separatedBy: "\n")
        guard let h = head(lines[0]) else { return nil }
        var i = 1
        if h.kind == "Comment" || h.kind == "Quote" {
            if i < lines.count, lines[i].trimmingCharacters(in: .whitespaces) == "Selected text:" { i += 1 }
            var words: [String] = []
            while i < lines.count, lines[i].prefixMatch(of: /\ {0,3}>/) != nil {
                words.append(lines[i].replacing(/^\ {0,3}>\ ?/, with: ""))
                i += 1
            }
            return MessageComment(quoted: words.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines),
                                  note: note(lines, from: i))
        }
        if h.kind == "Element comment" { return element(Array(lines.dropFirst())) }
        var file: String?
        var code = MessageComment.Code(file: "", from: 0, to: 0)
        while i < lines.count, lines[i].prefixMatch(of: /```/) == nil {
            if let m = lines[i].wholeMatch(of: /(File|Side|Diff|Truncated):\ ?(.*)/) {
                let v = String(m.output.2)
                switch m.output.1 {
                case "File":
                    if let at = v.wholeMatch(of: /(.*):(\d+)(?:-(\d+))?/), let from = Int(at.output.2) {
                        file = String(at.output.1)
                        code.from = from
                        code.to = at.output.3.flatMap { Int($0) } ?? from
                    }
                case "Side": code.old = v == "old"
                case "Diff": if let d = diff(v) { code.diff = d }
                default: if let o = omitted(v) { code.omitted = o }
                }
            }
            i += 1
        }
        let (body, lang, after) = fenced(lines, at: i)
        guard let file else { return nil }
        code.file = file
        if let lang, !lang.isEmpty { code.lang = lang }
        return MessageComment(quoted: body, note: note(lines, from: after), code: code)
    }

    /// The rest of an `Element comment N` block (after its head).
    private static func element(_ lines: [String]) -> MessageComment? {
        var url: String?, selector: String?
        var e = MessageComment.Element(url: "", selector: "")
        var i = 0
        while i < lines.count, lines[i].prefixMatch(of: /```/) == nil {
            if let m = lines[i].wholeMatch(of: /(Page|Element|Component|Source|Text|Truncated):\ ?(.*)/) {
                let v = String(m.output.2)
                switch m.output.1 {
                case "Page": url = v
                case "Element": selector = v
                case "Component":
                    if let c = v.wholeMatch(of: /(.*?)(?:\ \((.*)\))?/) {
                        e.component = String(c.output.1)
                        if let s = c.output.2, !s.isEmpty { e.source = String(s) }
                    }
                case "Source": e.source = v
                case "Text": e.text = v
                default: if let o = omitted(v) { e.omitted = o }
                }
            }
            i += 1
        }
        let (body, _, after) = fenced(lines, at: i)
        guard let url, let selector else { return nil }
        e.url = url
        e.selector = selector
        return MessageComment(quoted: body, note: note(lines, from: after), element: e)
    }

    /// The fenced code at `i` (its lines and language) and the line after its closing fence.
    private static func fenced(_ lines: [String], at i: Int) -> (String, String?, Int) {
        guard i < lines.count, let open = lines[i].wholeMatch(of: /(`{3,})(.*)/) else { return ("", nil, i) }
        let f = String(open.output.1)
        var j = i + 1
        var code: [String] = []
        while j < lines.count, lines[j] != f {
            code.append(lines[j])
            j += 1
        }
        return (code.joined(separator: "\n"), String(open.output.2), j + 1)
    }

    /// `the first 60 of 80 lines` → 20.
    private static func omitted(_ v: String) -> Int? {
        guard let t = v.wholeMatch(of: /the first (\d+) of (\d+) lines/), let shown = Int(t.output.1), let all = Int(t.output.2) else { return nil }
        return all - shown
    }

    private static func note(_ lines: [String], from i: Int) -> String {
        i < lines.count ? lines[i...].joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines) : ""
    }

    private static func trimEnd(_ s: String) -> String {
        var t = Substring(s)
        while let last = t.last, last.isWhitespace { t = t.dropLast() }
        return String(t)
    }
}
