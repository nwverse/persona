import SwiftUI
import PersonaWire

// What a personal Agent's conversation page draws (#41199, #41747): the words, and one collapsed line for the
// thinking, tool steps and background work between them (super rule 2). Inside an opened run each step stays one
// short line until opened, and opened shows everything the call was given and everything it gave back, each field by
// its name, never as raw JSON. Projections run off the main actor and update incrementally from what changed (R4).

/// One step of an Agent's work: its thinking, a tool's call or what the tool answered, background work, or a block of a
/// type this version does not know.
nonisolated struct PersonalAgentStep: Identifiable, Hashable, Sendable {
    enum Kind: Hashable, Sendable {
        case thinking
        /// A tool's call, by the tool's name.
        case call(String)
        case output
        case background, subagent
        /// Anything else, by the block's type.
        case other(String)
    }

    enum State: Hashable, Sendable {
        case done, running, failed
    }

    /// One named field of a step's input or payload, retained in full for the expanded view.
    struct Field: Identifiable, Hashable, Sendable {
        var name: String
        var value: String
        /// Monospaced for paths, commands, flags, numbers and ASCII tokens; proportional for prose.
        var code: Bool
        /// Disambiguates duplicate field names inside one step so `ForEach` ids stay unique.
        var occurrence: Int

        var id: String { occurrence == 0 ? name : "\(name)#\(occurrence)" }

        init(name: String, value: String, code: Bool? = nil, occurrence: Int = 0) {
            self.name = name
            self.value = value
            self.code = code ?? Self.looksLikeCode(name: name, value: value)
            self.occurrence = occurrence
        }

        private static let codeKeys: Set<String> = [
            "command", "cmd", "cwd", "dir", "directory", "path", "file_path", "filePath",
            "notebook_path", "url", "uri", "pattern", "patch", "diff", "script", "code",
            "exitCode", "exit_code", "mimeType", "mime_type",
        ]

        private static func looksLikeCode(name: String, value: String) -> Bool {
            if !name.isEmpty {
                let leaf = name.split(separator: ".").last.map(String.init) ?? name
                if codeKeys.contains(leaf) || name.hasPrefix("env.") || name.contains(".env.") {
                    return true
                }
            }
            var sawNonWhitespace = false
            for scalar in value.unicodeScalars.prefix(200) {
                if !scalar.isASCII { return false }
                if scalar.properties.isWhitespace { return false }
                sawNonWhitespace = true
            }
            return sawNonWhitespace
        }
    }

    /// Folded one-line preview cap; expanded `text` and `fields` are never cut here.
    static let previewLimit = 160
    /// Upper bound on flattened fields per step, far past any call someone reads, so pathological payloads never stall.
    static let maxFields = 500
    /// Maximum nesting depth when flattening nested objects or arrays.
    static let maxDepth = 32

    private static let wordKeys = [
        "text", "summary", "thinking", "lastMessage", "output", "content", "parts", "message", "title", "description",
    ]
    private static let nameKeys = ["name", "label"]
    private static let priorityFieldKeys = [
        "command", "description", "title", "subject", "name", "file_path", "filePath",
        "notebook_path", "path", "cwd", "url", "uri", "query", "pattern", "prompt",
        "text", "summary", "content", "output", "message",
    ]
    private static let runningStates: Set<String> = [
        "running", "working", "in_progress", "in-progress", "in progress", "pending", "started",
    ]

    var id: String
    var kind: Kind
    /// A job's or subagent's own label (`label` / `name` on the block); "" when `kind` names the step.
    var label: String
    /// Short single-line summary shown while the step is folded.
    var preview: String
    /// Full words of the step (thinking, tool summary, or tool output text), never cut.
    var text: String
    /// All structured fields of the call's input and remaining payload, each by its name, never cut.
    var fields: [Field]
    var state: State

    var failed: Bool { state == .failed }
    var running: Bool { state == .running }
    var hasDetails: Bool { !text.isEmpty || !fields.isEmpty }

    /// Nil for a block that is no step: words, a reaction with an emoji, an attachment, or an empty thought.
    /// `role` is the message's: all a "reasoning" message says is thinking, all a "tool" message says is a tool's answer.
    init?(_ block: PersonalAgentBlock, role: String, id: String) {
        let normalizedType = block.type.replacingOccurrences(of: "_", with: "-")
        let resolvedKind: Kind
        switch normalizedType {
        case "text" where role == "reasoning" || role == "thinking", "thinking", "reasoning", "redacted-thinking":
            resolvedKind = .thinking
        case "text" where role == "tool", "tool-result":
            resolvedKind = .output
        case "text", "attachment":
            return nil
        case "reaction" where !Self.trimmed(block.emoji).isEmpty:
            return nil
        case "tool-call", "tool-use":
            resolvedKind = .call(block.name ?? "")
        case "background-task":
            resolvedKind = .background
        case "subagent":
            resolvedKind = .subagent
        default:
            resolvedKind = .other(block.type)
        }

        let object = block.raw.object ?? [:]
        var saidKey: String?
        var words = ""
        for key in Self.wordKeys {
            let extracted = Self.wordsOf(object[key])
            if !extracted.isEmpty {
                saidKey = key
                words = extracted
                break
            }
        }
        if words.isEmpty {
            let fallback = Self.trimmed(block.text)
            if !fallback.isEmpty {
                saidKey = "text"
                words = fallback
            } else {
                let summary = Self.trimmed(block.summary)
                if !summary.isEmpty {
                    saidKey = "summary"
                    words = summary
                }
            }
        }

        var nameKey: String?
        var resolvedLabel = ""
        for key in Self.nameKeys {
            if let s = object[key]?.string {
                let trimmed = Self.trimmed(s)
                if !trimmed.isEmpty {
                    nameKey = key
                    resolvedLabel = trimmed
                    break
                }
            }
        }

        let answerJSON: JSONValue? = resolvedKind == .thinking ? nil : Self.spelledJSON(words)
        let resolvedText = answerJSON == nil ? words : ""

        var builtFields: [Field] = []
        var seenNames: [String: Int] = [:]
        if resolvedKind != .thinking {
            if let answerJSON {
                Self.addFields(from: answerJSON, name: "", depth: 0, into: &builtFields, seen: &seenNames)
            }
            if let rawInput = object["input"] {
                let parsedInput = Self.unwrapJSON(rawInput)
                let rootName: String
                if case .object = parsedInput { rootName = "" } else { rootName = "input" }
                Self.addFields(from: parsedInput, name: rootName, depth: 0, into: &builtFields, seen: &seenNames)
            }
            var excluded: Set<String> = ["type", "status", "state", "input", "isError", "is_error"]
            if let saidKey { excluded.insert(saidKey) }
            if let nameKey { excluded.insert(nameKey) }
            var rest: [String: JSONValue] = [:]
            for (key, value) in object {
                if excluded.contains(key) || Self.isSkippedMetadata(key, value: value) { continue }
                rest[key] = value
            }
            if !rest.isEmpty {
                Self.addFields(from: .object(rest), name: "", depth: 0, into: &builtFields, seen: &seenNames)
            }
        }
        if builtFields.count > Self.maxFields {
            builtFields = Array(builtFields.prefix(Self.maxFields))
            builtFields.append(Field(name: "", value: "…", code: false))
        }

        let resolvedState = Self.parseState(block: block, object: object)
        let resolvedPreview = Self.makePreview(
            kind: resolvedKind,
            label: resolvedLabel,
            text: resolvedText,
            rawInput: object["input"],
            fields: builtFields
        )

        self.id = id
        self.kind = resolvedKind
        self.label = resolvedLabel
        self.preview = resolvedPreview
        self.text = resolvedText
        self.fields = builtFields
        self.state = resolvedState
    }

    /// True when the block is a non-step blank text or an empty thought that draws nothing.
    static func isBlankBlock(_ block: PersonalAgentBlock, role: String) -> Bool {
        let normalizedType = block.type.replacingOccurrences(of: "_", with: "-")
        if normalizedType == "text", (block.text ?? "").allSatisfy(\.isWhitespace) {
            return true
        }
        if normalizedType == "redacted-thinking" || normalizedType == "thinking" || normalizedType == "reasoning" {
            let obj = block.raw.object ?? [:]
            for key in wordKeys where !wordsOf(obj[key]).isEmpty { return false }
            return trimmed(block.text).isEmpty && trimmed(block.summary).isEmpty
        }
        return false
    }

    private static func trimmed(_ value: String?) -> String {
        (value ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private static func parseState(block: PersonalAgentBlock, object: [String: JSONValue]) -> State {
        let raw = (block.status ?? object["state"]?.string ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let isError = object["isError"]?.bool == true || object["is_error"]?.bool == true
        if isError || raw.contains("fail") || raw.contains("error") {
            return .failed
        }
        if runningStates.contains(raw) {
            return .running
        }
        return .done
    }

    private static func makePreview(
        kind: Kind,
        label: String,
        text: String,
        rawInput: JSONValue?,
        fields: [Field]
    ) -> String {
        let raw: String
        switch kind {
        case .thinking:
            raw = text
        case .call:
            if !text.isEmpty {
                raw = text
            } else if let rawInput {
                let parsed = unwrapJSON(rawInput)
                let subject = ToolNaming.subject(parsed)
                if !subject.isEmpty {
                    raw = subject
                } else {
                    raw = fieldPreview(fields)
                }
            } else {
                raw = fieldPreview(fields)
            }
        case .output:
            raw = text.isEmpty ? outputPreview(fields) : text
        case .background, .subagent:
            let parts = [label, singleLine(text)].filter { !$0.isEmpty }
            raw = parts.joined(separator: " · ")
        case .other:
            raw = text
        }
        return clipPreview(singleLine(raw))
    }

    /// A result of several parts folds to the first words in it, without the path of the field they are in.
    private static func outputPreview(_ fields: [Field]) -> String {
        let words = fields.first { !$0.value.isEmpty && ($0.name == "text" || $0.name.hasSuffix(".text")) }
        return words?.value ?? fieldPreview(fields)
    }

    private static func fieldPreview(_ fields: [Field]) -> String {
        guard let candidate = fields.first(where: { !$0.value.isEmpty && !$0.name.hasSuffix(".type") && $0.name != "type" })
            ?? fields.first(where: { !$0.value.isEmpty })
        else { return "" }
        return candidate.name.isEmpty ? candidate.value : "\(candidate.name): \(candidate.value)"
    }

    private static func singleLine(_ text: String) -> String {
        text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
    }

    private static func clipPreview(_ text: String) -> String {
        guard text.count > previewLimit else { return text }
        return String(text.prefix(previewLimit)) + "…"
    }

    private static func isSkippedMetadata(_ key: String, value: JSONValue) -> Bool {
        if key == "id" || key.hasSuffix("Id") || key.hasSuffix("ID") || key.hasSuffix("_id") {
            return true
        }
        if case .number = value {
            if key.hasSuffix("At") || key.hasSuffix("_at") || key.hasSuffix("Ms") || key.hasSuffix("_ms") {
                return true
            }
        }
        return false
    }

    private static func unwrapJSON(_ value: JSONValue) -> JSONValue {
        if case .string(let s) = value, let decoded = spelledJSON(s) { return decoded }
        return value
    }

    /// Decodes a JSON object or array spelled inside a string (bridges sometimes send tool input or output as JSON text).
    private static func spelledJSON(_ text: String) -> JSONValue? {
        let s = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let first = s.first, first == "{" || first == "[" else { return nil }
        guard let data = s.data(using: .utf8),
              let value = try? JSON.decoder.decode(JSONValue.self, from: data)
        else { return nil }
        switch value {
        case .object, .array: return value
        default: return nil
        }
    }

    /// Extracts plain words from a string or an array of pure text parts (`[{"type":"text","text":"..."}]`).
    /// Mixed or annotated part arrays return "" so `addFields` retains every part and key.
    private static func wordsOf(_ value: JSONValue?) -> String {
        guard let value else { return "" }
        switch value {
        case .string(let s):
            return s.trimmingCharacters(in: .whitespacesAndNewlines)
        case .array(let items):
            guard !items.isEmpty else { return "" }
            var parts: [String] = []
            parts.reserveCapacity(items.count)
            for item in items {
                guard case .object(let obj) = item, case .string(let partText)? = obj["text"] else { return "" }
                for (k, v) in obj {
                    if k == "text" { continue }
                    if k == "type", case .string("text") = v { continue }
                    return ""
                }
                parts.append(partText)
            }
            return parts.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
        default:
            return ""
        }
    }

    private static func orderedKeys(_ object: [String: JSONValue]) -> [String] {
        var first: [String] = []
        var picked: Set<String> = []
        for key in priorityFieldKeys where object[key] != nil {
            first.append(key)
            picked.insert(key)
        }
        let rest = object.keys.filter { !picked.contains($0) }.sorted()
        return first + rest
    }

    private static func scalarArrayText(_ items: [JSONValue]) -> String? {
        var parts: [String] = []
        parts.reserveCapacity(items.count)
        for item in items {
            switch item {
            case .string(let s):
                if spelledJSON(s) != nil || s.contains(where: \.isNewline) { return nil }
                let clean = s.trimmingCharacters(in: .whitespacesAndNewlines)
                if !clean.isEmpty { parts.append(clean) }
            case .bool(let b):
                parts.append(b ? "true" : "false")
            case .number:
                if let s = item.string { parts.append(s) }
            case .null, .array, .object:
                return nil
            }
        }
        return parts.isEmpty ? nil : parts.joined(separator: ", ")
    }

    private static func appendField(
        name: String,
        value: String,
        code: Bool? = nil,
        into fields: inout [Field],
        seen: inout [String: Int]
    ) {
        let occurrence = seen[name, default: 0]
        seen[name] = occurrence + 1
        fields.append(Field(name: name, value: value, code: code, occurrence: occurrence))
    }

    private static func addFields(
        from value: JSONValue,
        name: String,
        depth: Int,
        into fields: inout [Field],
        seen: inout [String: Int]
    ) {
        guard fields.count <= maxFields else { return }
        let inner = unwrapJSON(value)
        switch inner {
        case .null:
            return
        case .string(let s):
            guard !s.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
            appendField(name: name, value: s, into: &fields, seen: &seen)
        case .bool(let b):
            appendField(name: name, value: b ? "true" : "false", code: true, into: &fields, seen: &seen)
        case .number:
            guard let s = inner.string else { return }
            appendField(name: name, value: s, code: true, into: &fields, seen: &seen)
        case .array(let items):
            guard !items.isEmpty else { return }
            if let joined = scalarArrayText(items) {
                appendField(name: name, value: joined, into: &fields, seen: &seen)
                return
            }
            if depth >= maxDepth {
                appendField(name: name, value: "…", code: false, into: &fields, seen: &seen)
                return
            }
            for (index, item) in items.enumerated() {
                guard fields.count <= maxFields else { return }
                let childName = name.isEmpty ? String(index) : "\(name).\(index)"
                addFields(from: item, name: childName, depth: depth + 1, into: &fields, seen: &seen)
            }
        case .object(let obj):
            guard !obj.isEmpty else { return }
            if depth >= maxDepth {
                appendField(name: name, value: "…", code: false, into: &fields, seen: &seen)
                return
            }
            for key in orderedKeys(obj) {
                guard fields.count <= maxFields else { return }
                guard let child = obj[key] else { continue }
                let childName = name.isEmpty ? key : "\(name).\(key)"
                addFields(from: child, name: childName, depth: depth + 1, into: &fields, seen: &seen)
            }
        }
    }
}

/// What the page draws for a conversation: a message's words, or the steps between words as one line.
nonisolated enum PersonalAgentLine: Identifiable, Hashable, Sendable {
    /// The message with the blocks that are words only.
    case words(PersonalAgentMessage)
    /// A run of steps, of one message or of several in a row; `id` is its first message's.
    case steps(id: String, [PersonalAgentStep])

    var id: String {
        switch self {
        case .words(let message): message.id
        case .steps(id: let id, _): "steps:" + id
        }
    }

    /// A message's steps come before its words, as other chats have the work above the answer, and join the steps right
    /// before them. A text with nothing in it is left out. Consecutive step runs accumulate without copying arrays per
    /// message.
    static func lines(of messages: [PersonalAgentMessage]) -> [PersonalAgentLine] {
        PersonalAgentProjection.buildLinesAndSpans(messages, startingAt: 0).lines
    }
}

/// Incremental line projection for a personal Agent conversation (#41747): a tail event updates only the changed tail,
/// and an older page prepends and merges only at the front boundary, matching `PersonalAgentLine.lines(of:)` exactly.
nonisolated struct PersonalAgentProjection: Sendable {
    struct Chunk: Equatable, Sendable {
        var coord: Int
        var count: Int
    }

    struct Span: Equatable, Sendable {
        var firstCoord: Int
        var lastCoord: Int
        /// Per-message step counts for `.steps` lines, so rolling back a replaced tail pops only the replaced suffix's
        /// steps without re-scanning earlier steps in the same run. Empty for `.words` lines.
        var chunks: [Chunk]
    }

    struct Update: Sendable {
        var revision: Int
        var lines: [PersonalAgentLine]
        var messageCount: Int
        var keptEarlier: Bool
        var tailGrew: Bool
        var changed: Bool
        var warmTargets: [PersonalAgentMessage]
    }

    private(set) var messages: [PersonalAgentMessage] = []
    private var messageIDs: Set<String> = []
    private(set) var lines: [PersonalAgentLine] = []
    private var spans: [Span] = []
    /// Logical coordinate of `messages[0]`: prepending `k` older messages lowers `indexOffset` by `k` so existing spans
    /// never need their coordinates shifted.
    private var indexOffset: Int = 0
    /// True when every retained message has a non-nil non-decreasing `position`.
    private var monotonicPositions: Bool = true
    /// True when every retained message has a distinct `id`.
    private var uniqueIDs: Bool = true
    private(set) var revision: Int = 0

    /// Applies the newest page from a reload / `agents` event. When the history is ordered by position and overlaps only
    /// at the tail (the normal case), finds the cut point from the end in O(page.count) and projects only the changed
    /// tail messages.
    mutating func applyLatest(_ page: [PersonalAgentMessage]) -> Update {
        let oldCount = messages.count
        let oldTailID = messages.last?.id
        let newestIDs = Set(page.map(\.id))
        let firstPos = page.first?.position ?? .max

        if monotonicPositions && uniqueIDs {
            var overlapRemaining = 0
            for id in newestIDs where messageIDs.contains(id) { overlapRemaining += 1 }

            var cut = messages.count
            var seenOverlap: Set<String> = []
            while cut > 0 {
                let m = messages[cut - 1]
                let inNewest = newestIDs.contains(m.id)
                let atOrAfterFirst = (m.position ?? .max) >= firstPos
                if inNewest || atOrAfterFirst {
                    if inNewest { seenOverlap.insert(m.id) }
                    cut -= 1
                } else {
                    break
                }
            }

            if seenOverlap.count == overlapRemaining {
                let existingTailCount = messages.count - cut
                let commonLimit = min(existingTailCount, page.count)
                var common = 0
                while common < commonLimit && messages[cut + common] == page[common] {
                    common += 1
                }
                if common == existingTailCount && common == page.count {
                    return Update(
                        revision: revision,
                        lines: lines,
                        messageCount: messages.count,
                        keptEarlier: cut > 0,
                        tailGrew: false,
                        changed: false,
                        warmTargets: []
                    )
                }

                let dirtyIndex = cut + common
                let newSuffix = Array(page[common...])
                replaceTail(fromIndex: dirtyIndex, with: newSuffix)
                revision += 1
                let tailGrew = messages.last?.id != oldTailID || messages.count > oldCount
                return Update(
                    revision: revision,
                    lines: lines,
                    messageCount: messages.count,
                    keptEarlier: cut > 0,
                    tailGrew: tailGrew,
                    changed: true,
                    warmTargets: newSuffix
                )
            }
        }

        // Fallback for non-monotonic positions or out-of-order ids: exact equivalence with full filtering.
        let kept = messages.filter { !newestIDs.contains($0.id) && ($0.position ?? .max) < firstPos }
        let next = kept + page
        if next == messages {
            return Update(
                revision: revision,
                lines: lines,
                messageCount: messages.count,
                keptEarlier: !kept.isEmpty,
                tailGrew: false,
                changed: false,
                warmTargets: []
            )
        }
        rebuildAll(from: next)
        revision += 1
        let tailGrew = messages.last?.id != oldTailID || messages.count > oldCount
        return Update(
            revision: revision,
            lines: lines,
            messageCount: messages.count,
            keptEarlier: !kept.isEmpty,
            tailGrew: tailGrew,
            changed: true,
            warmTargets: page
        )
    }

    /// Prepends an older page ("Load Earlier"), projecting only the newly added older messages and merging only at the
    /// front boundary if both sides end/begin with a step run.
    mutating func prependOlder(_ page: [PersonalAgentMessage]) -> Update {
        let older = page.filter { !messageIDs.contains($0.id) }
        guard !older.isEmpty else {
            return Update(
                revision: revision,
                lines: lines,
                messageCount: messages.count,
                keptEarlier: !messages.isEmpty,
                tailGrew: false,
                changed: false,
                warmTargets: []
            )
        }

        indexOffset -= older.count
        var (olderLines, olderSpans) = Self.buildLinesAndSpans(older, startingAt: indexOffset)

        if monotonicPositions {
            var prevPos: Int?
            for m in older {
                if let pos = m.position, prevPos.map({ $0 <= pos }) ?? true {
                    prevPos = pos
                } else {
                    monotonicPositions = false
                    break
                }
            }
            if monotonicPositions, let lastOlder = prevPos, let firstExisting = messages.first?.position, lastOlder > firstExisting {
                monotonicPositions = false
            }
        }

        for m in older { messageIDs.insert(m.id) }
        messages.insert(contentsOf: older, at: 0)
        uniqueIDs = (messageIDs.count == messages.count)

        if !olderLines.isEmpty {
            if case .steps(id: let oldID, var oldSteps) = olderLines.last,
               case .steps(id: _, let existingSteps) = lines.first {
                olderLines.removeLast()
                var mergedSpan = olderSpans.removeLast()
                let firstExistingSpan = spans[0]
                oldSteps.append(contentsOf: existingSteps)
                mergedSpan.lastCoord = firstExistingSpan.lastCoord
                mergedSpan.chunks.append(contentsOf: firstExistingSpan.chunks)
                lines[0] = .steps(id: oldID, oldSteps)
                spans[0] = mergedSpan
            }
            if !olderLines.isEmpty {
                lines.insert(contentsOf: olderLines, at: 0)
                spans.insert(contentsOf: olderSpans, at: 0)
            }
        }

        revision += 1
        return Update(
            revision: revision,
            lines: lines,
            messageCount: messages.count,
            keptEarlier: true,
            tailGrew: false,
            changed: true,
            warmTargets: older
        )
    }

    private mutating func replaceTail(fromIndex dirtyIndex: Int, with newSuffix: [PersonalAgentMessage]) {
        for idx in dirtyIndex ..< messages.count {
            messageIDs.remove(messages[idx].id)
        }
        messages.removeSubrange(dirtyIndex...)

        var prevPos = messages.last?.position
        for m in newSuffix {
            if monotonicPositions {
                if let pos = m.position, prevPos.map({ $0 <= pos }) ?? true {
                    prevPos = pos
                } else {
                    monotonicPositions = false
                }
            }
            messageIDs.insert(m.id)
        }
        messages.append(contentsOf: newSuffix)
        uniqueIDs = (messageIDs.count == messages.count)

        let cutCoord = dirtyIndex + indexOffset
        rollbackTail(fromCoord: cutCoord)
        appendLines(of: newSuffix, startingAt: cutCoord)
    }

    private mutating func rollbackTail(fromCoord cutCoord: Int) {
        while let lastSpan = spans.last, lastSpan.firstCoord >= cutCoord {
            spans.removeLast()
            lines.removeLast()
        }
        guard var lastSpan = spans.last, lastSpan.lastCoord >= cutCoord else { return }
        var removedSteps = 0
        while let chunk = lastSpan.chunks.last, chunk.coord >= cutCoord {
            removedSteps += chunk.count
            lastSpan.chunks.removeLast()
        }
        if lastSpan.chunks.isEmpty {
            spans.removeLast()
            lines.removeLast()
            return
        }
        lastSpan.lastCoord = lastSpan.chunks[lastSpan.chunks.count - 1].coord
        spans[spans.count - 1] = lastSpan
        if removedSteps > 0, case .steps(id: let id, var existing) = lines.removeLast() {
            existing.removeLast(removedSteps)
            lines.append(.steps(id: id, existing))
        }
    }

    private mutating func appendLines(of suffix: [PersonalAgentMessage], startingAt startCoord: Int) {
        let (tailLines, tailSpans) = Self.buildLinesAndSpans(suffix, startingAt: startCoord)
        guard !tailLines.isEmpty else { return }

        var startIndex = 0
        if case .steps = lines.last, case .steps(id: _, let incomingSteps) = tailLines[0] {
            if case .steps(id: let id, var existingSteps) = lines.removeLast() {
                existingSteps.append(contentsOf: incomingSteps)
                lines.append(.steps(id: id, existingSteps))
            }
            var existingSpan = spans.removeLast()
            existingSpan.lastCoord = tailSpans[0].lastCoord
            existingSpan.chunks.append(contentsOf: tailSpans[0].chunks)
            spans.append(existingSpan)
            startIndex = 1
        }
        if startIndex < tailLines.count {
            lines.append(contentsOf: tailLines[startIndex...])
            spans.append(contentsOf: tailSpans[startIndex...])
        }
    }

    private mutating func rebuildAll(from next: [PersonalAgentMessage]) {
        messages = next
        messageIDs = Set(next.map(\.id))
        uniqueIDs = (messageIDs.count == next.count)
        indexOffset = 0
        monotonicPositions = true
        var prevPos: Int?
        for m in next {
            if let pos = m.position, prevPos.map({ $0 <= pos }) ?? true {
                prevPos = pos
            } else {
                monotonicPositions = false
                break
            }
        }
        let built = Self.buildLinesAndSpans(next, startingAt: 0)
        lines = built.lines
        spans = built.spans
    }

    static func buildLinesAndSpans(
        _ messages: [PersonalAgentMessage],
        startingAt startCoord: Int
    ) -> (lines: [PersonalAgentLine], spans: [Span]) {
        var outLines: [PersonalAgentLine] = []
        var outSpans: [Span] = []
        var openRunID: String?
        var openRunSteps: [PersonalAgentStep] = []
        var openRunChunks: [Chunk] = []

        func flushRun() {
            guard let id = openRunID, let first = openRunChunks.first, let last = openRunChunks.last else { return }
            outLines.append(.steps(id: id, openRunSteps))
            outSpans.append(Span(firstCoord: first.coord, lastCoord: last.coord, chunks: openRunChunks))
            openRunID = nil
            openRunSteps = []
            openRunChunks = []
        }

        for (offset, message) in messages.enumerated() {
            let coord = startCoord + offset
            var words = message
            words.blocks = []
            var stepCount = 0
            for (n, block) in message.blocks.enumerated() {
                if PersonalAgentStep.isBlankBlock(block, role: message.role) { continue }
                if let step = PersonalAgentStep(block, role: message.role, id: "\(message.id)#\(n)") {
                    if openRunID == nil { openRunID = message.id }
                    openRunSteps.append(step)
                    stepCount += 1
                } else {
                    words.blocks.append(block)
                }
            }
            if stepCount > 0 {
                openRunChunks.append(Chunk(coord: coord, count: stepCount))
            }
            if !words.blocks.isEmpty {
                flushRun()
                outLines.append(.words(words))
                outSpans.append(Span(firstCoord: coord, lastCoord: coord, chunks: []))
            }
        }
        flushRun()
        return (outLines, outSpans)
    }
}

/// Finished transcript snapshot handed from the background worker to the main-actor view model.
nonisolated struct PersonalAgentTranscriptSnapshot: Sendable {
    var revision: Int
    var lines: [PersonalAgentLine]
    var messageCount: Int
    var keptEarlier: Bool
    var tailGrew: Bool
    var changed: Bool
}

/// Serializes all history merging, incremental line projection and reply Markdown warming off the main actor.
actor PersonalAgentTranscriptWorker {
    private var projection = PersonalAgentProjection()

    func applyLatest(_ page: [PersonalAgentMessage], warmReplies: Bool = true) -> PersonalAgentTranscriptSnapshot {
        let update = projection.applyLatest(page)
        if warmReplies, !update.warmTargets.isEmpty {
            PersonalAgentReply.warmSync(update.warmTargets)
        }
        return PersonalAgentTranscriptSnapshot(
            revision: update.revision,
            lines: update.lines,
            messageCount: update.messageCount,
            keptEarlier: update.keptEarlier,
            tailGrew: update.tailGrew,
            changed: update.changed
        )
    }

    func prependOlder(_ page: [PersonalAgentMessage], warmReplies: Bool = true) -> PersonalAgentTranscriptSnapshot {
        let update = projection.prependOlder(page)
        if warmReplies, !update.warmTargets.isEmpty {
            PersonalAgentReply.warmSync(update.warmTargets)
        }
        return PersonalAgentTranscriptSnapshot(
            revision: update.revision,
            lines: update.lines,
            messageCount: update.messageCount,
            keptEarlier: update.keptEarlier,
            tailGrew: update.tailGrew,
            changed: update.changed
        )
    }
}

/// Main-actor view model holding the latest finished projection; compares integer revisions, never whole histories.
@MainActor @Observable final class PersonalAgentTranscript {
    private(set) var lines: [PersonalAgentLine] = []
    private(set) var revision = 0
    private(set) var tailRevision = 0
    private(set) var messageCount = 0
    @ObservationIgnored private lazy var worker = PersonalAgentTranscriptWorker()

    init() {}

    /// Applies the newest page off the main actor and publishes only if the projection revision advanced.
    /// Returns whether earlier messages before the newest page were retained.
    func applyLatest(_ page: [PersonalAgentMessage], warmReplies: Bool = true) async -> Bool {
        let snapshot = await worker.applyLatest(page, warmReplies: warmReplies)
        publish(snapshot)
        return snapshot.keptEarlier
    }

    /// Prepends an older page off the main actor and publishes only if the projection revision advanced.
    func prependOlder(_ page: [PersonalAgentMessage], warmReplies: Bool = true) async {
        let snapshot = await worker.prependOlder(page, warmReplies: warmReplies)
        publish(snapshot)
    }

    /// Publishes a finished snapshot in O(1) by comparing integer revisions, never message arrays.
    func publish(_ snapshot: PersonalAgentTranscriptSnapshot) {
        guard snapshot.revision > revision else { return }
        revision = snapshot.revision
        lines = snapshot.lines
        messageCount = snapshot.messageCount
        if snapshot.tailGrew { tailRevision += 1 }
    }
}

@MainActor extension PersonalAgentStep {
    /// Its plain name in the words the other chats use, without status suffix.
    var name: String {
        switch kind {
        case .thinking: String(localized: "Thinking [Message Views a62acb]")
        case .call(let tool): tool.isEmpty ? String(localized: "Tool") : ToolPresentation.verb(tool)
        case .output: String(localized: "Tool Output")
        case .background: String(localized: "Background Task")
        case .subagent: String(localized: "Subagent [Session Overview]")
        case .other(let type): ToolNaming.humanize(type)
        }
    }

    /// Its name in the words the other chats use, and that it failed.
    var title: String {
        failed ? name + " · " + String(localized: "Failed") : name
    }

    /// Symbol from the design system's icon vocabulary, matching ordinary Agent chats.
    var symbol: String {
        switch kind {
        case .thinking: Theme.Icon.memory
        case .call(let tool): tool.isEmpty ? Theme.Icon.unknownTool : ToolPresentation.symbol(tool)
        case .output: Theme.Icon.followOn
        case .background: Theme.Icon.backgroundTask
        case .subagent: Theme.Icon.subagent
        case .other: Theme.Icon.unknownTool
        }
    }

    var truncationMode: Text.TruncationMode {
        if case .call(let tool) = kind {
            return ToolPresentation.truncation(tool, subject: preview)
        }
        return .tail
    }

    /// A run's collapsed line: the one step there is by its name, several by their number. What a tool answered belongs to
    /// its call and is not counted.
    static func summary(_ steps: [PersonalAgentStep]) -> String {
        let counted = steps.filter { $0.kind != .output }
        if counted.count > 1 { return String(localized: "\(counted.count) steps") }
        return (counted.first ?? steps.first)?.title ?? ""
    }
}

/// Persists opened runs and opened steps in `OpenTools` by step id, so an opened run and its opened steps stay open
/// across lazy scrolling, tail updates, and older-page prepends that merge into the front of the run.
@MainActor enum PersonalAgentOpenState {
    private static let runPrefix = "pa-run:"
    private static let stepPrefix = "pa-step:"

    static func isRunOpen(_ steps: [PersonalAgentStep], in openTools: OpenTools) -> Bool {
        steps.contains { openTools.isOpen(runPrefix + $0.id) == true }
    }

    static func setRunOpen(_ steps: [PersonalAgentStep], _ open: Bool, in openTools: OpenTools) {
        for step in steps {
            openTools.set(runPrefix + step.id, open)
        }
    }

    static func isStepOpen(_ step: PersonalAgentStep, in openTools: OpenTools) -> Bool {
        openTools.isOpen(stepPrefix + step.id) == true
    }

    static func setStepOpen(_ step: PersonalAgentStep, _ open: Bool, in openTools: OpenTools) {
        openTools.set(stepPrefix + step.id, open)
    }
}

/// A run of steps as one line, collapsed until it is opened; inside, each step stays one short line until opened, then
/// shows its full words and all fields by name to read and copy.
struct PersonalAgentStepsLine: View, Equatable {
    nonisolated let steps: [PersonalAgentStep]
    @Environment(\.openTools) private var openTools
    @State private var ownOpen = false

    nonisolated static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.steps == rhs.steps
    }

    private var isOpen: Binding<Bool> {
        Binding(
            get: {
                if let openTools { return PersonalAgentOpenState.isRunOpen(steps, in: openTools) }
                return ownOpen
            },
            set: { next in
                if let openTools {
                    PersonalAgentOpenState.setRunOpen(steps, next, in: openTools)
                } else {
                    ownOpen = next
                }
            }
        )
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            DisclosureSection(isExpanded: isOpen) {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(steps) { step in PersonalAgentStepRow(step: step) }
                }
                .padding(.leading, Theme.Space.m)
                .overlay(alignment: .leading) {
                    Rectangle()
                        .fill(Color(uiColor: .separator))
                        .frame(width: Theme.Size.lineMedium)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            } label: {
                Text(PersonalAgentStep.summary(steps))
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .frame(minHeight: Theme.Size.tapTarget)
                    .accessibilityIdentifier("personalAgent.steps")
            }
            .inConversation()
        }
    }
}

private struct PersonalAgentStepRow: View, Equatable {
    nonisolated let step: PersonalAgentStep
    @Environment(\.openTools) private var openTools
    @State private var ownOpen = false

    nonisolated static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.step == rhs.step
    }

    private var isOpen: Binding<Bool> {
        Binding(
            get: {
                if let openTools { return PersonalAgentOpenState.isStepOpen(step, in: openTools) }
                return ownOpen
            },
            set: { next in
                if let openTools {
                    PersonalAgentOpenState.setStepOpen(step, next, in: openTools)
                } else {
                    ownOpen = next
                }
            }
        )
    }

    var body: some View {
        if step.hasDetails {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                DisclosureSection(isExpanded: isOpen) {
                    details
                } label: {
                    header
                        .frame(minHeight: Theme.Size.tapTarget)
                        .accessibilityIdentifier("personalAgent.step")
                }
                .inConversation()
            }
        } else {
            header
                .padding(.vertical, Theme.Space.xs)
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityIdentifier("personalAgent.step")
        }
    }

    private var header: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(step.symbol)
                .font(Theme.Font.label)
                .foregroundStyle(step.failed ? Theme.danger : Color.secondary)
            Text(step.name)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(step.failed ? Theme.danger : Color.primary)
                .lineLimit(1)
                .layoutPriority(1)
            if !step.preview.isEmpty {
                Text(step.preview)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(step.truncationMode)
            }
            if step.running {
                ProgressView().controlSize(.mini)
            } else if step.failed {
                ThemedIcon(Theme.Icon.errorFilled)
                    .font(Theme.Font.label)
                    .foregroundStyle(Theme.danger)
                    .accessibilityLabel(Text("Failed"))
            }
        }
    }

    @ViewBuilder private var details: some View {
        if step.kind == .output && step.fields.isEmpty && !step.text.isEmpty {
            CodeBlock(text: step.text, maxLines: 10)
        } else {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if !step.text.isEmpty {
                    if step.kind == .output {
                        CodeBlock(text: step.text, maxLines: 10)
                    } else {
                        Text(step.text)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.primary)
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }
                if !step.fields.isEmpty {
                    Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: Theme.Space.m, verticalSpacing: Theme.Space.xs) {
                        ForEach(step.fields) { field in
                            GridRow {
                                if field.name.isEmpty {
                                    Text(field.value)
                                        .font(Theme.Font.label)
                                        .foregroundStyle(.secondary)
                                        .gridCellColumns(2)
                                } else {
                                    Text(field.name)
                                        .font(Theme.Font.label)
                                        .foregroundStyle(.secondary)
                                        .scaledWidthCap(Theme.Size.box120)
                                    Text(field.value)
                                        .font(field.code ? Theme.Font.code : Theme.Font.caption)
                                        .foregroundStyle(.primary)
                                        .frame(maxWidth: .infinity, alignment: .leading)
                                        .textSelection(.enabled)
                                }
                            }
                        }
                    }
                    .accessibilityIdentifier("personalAgent.step.fields")
                }
            }
            .padding(Theme.Space.m)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        }
    }
}
