import Foundation

/// Read-only question blocks parsed from either multiple structured `Question` items or, only on a card answered
/// elsewhere (`terminal_only: true` with `answer_in`), the exact flattened multi-question text `orcahost`'s
/// `orcaToRead` (`answers.go`) sends for installed apps (`"1. Q\n• Choice — desc\n\n2. Q2\n• Choice"`, #41220, #42000;
/// mirrors Android's `ReadOnlyQuestions.kt` from #41802). Every other question keeps its header, text, and body intact.
nonisolated enum ReadQuestions {
    struct Choice: Equatable, Hashable, Identifiable, Sendable {
        var id: Int
        var label: String
        var description: String?
    }

    struct Block: Equatable, Hashable, Identifiable, Sendable {
        var id: Int
        var header: String?
        var question: String
        var body: String?
        var bodyFormat: String?
        var options: [Choice]
    }

    private static let optionBulletPrefix = "• "
    private static let optionDescriptionSeparator = " — "

    static func parse(_ interaction: Interaction) -> [Block] {
        let qs = interaction.questions ?? []
        if qs.isEmpty { return [] }
        if qs.count > 1 { return structured(qs) }
        let only = qs[0]
        if interaction.answeredElsewhere, let flattened = parseFlattenedOrca(only) {
            return flattened
        }
        return structured(qs)
    }

    static func isMulti(_ interaction: Interaction) -> Bool {
        parse(interaction).count > 1
    }

    /// Plain copyable text representing all questions and their choices.
    static func plainText(_ blocks: [Block]) -> String {
        blocks.map { block in
            var lines: [String] = []
            if let header = block.header?.trimmingCharacters(in: .whitespacesAndNewlines), !header.isEmpty {
                lines.append(header)
            }
            if !block.question.isEmpty {
                lines.append(block.question)
            }
            if let body = block.body?.trimmingCharacters(in: .whitespacesAndNewlines), !body.isEmpty {
                lines.append(body)
            }
            for opt in block.options {
                if let desc = opt.description, !desc.isEmpty {
                    lines.append("• \(opt.label) — \(desc)")
                } else {
                    lines.append("• \(opt.label)")
                }
            }
            return lines.joined(separator: "\n")
        }
        .filter { !$0.isEmpty }
        .joined(separator: "\n\n")
    }

    /// Parses the exact format produced by `orcahost`'s `orcaToRead` (`answers.go`) when flattening >= 2 questions:
    /// sequential `1. ...`, `2. ...`, ..., `n. ...` blocks joined by `"\n\n"`, each block containing prompt lines
    /// followed by zero or more `"• <label>"` or `"• <label> — <description>"` choice lines with no trailing prose
    /// after choices.
    private static func parseFlattenedOrca(_ only: Question) -> [Block]? {
        let hasHeader = !(only.header?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
        let hasBody = Question.hasBody(only.body)
        if !only.options.isEmpty || hasHeader || hasBody || only.multiSelect {
            return nil
        }
        let raw = only.question
        guard raw.contains("\n\n") else { return nil }
        let rawBlocks = raw.components(separatedBy: "\n\n")
        guard rawBlocks.count >= 2 else { return nil }

        var parsed: [Block] = []
        parsed.reserveCapacity(rawBlocks.count)
        for (index, block) in rawBlocks.enumerated() {
            let prefix = "\(index + 1). "
            let lines = block.components(separatedBy: "\n")
            guard let first = lines.first, first.hasPrefix(prefix) else { return nil }
            var promptLines = [first]
            var options: [Choice] = []
            var seenOption = false
            for line in lines.dropFirst() {
                if line.hasPrefix(optionBulletPrefix) {
                    seenOption = true
                    let rest = String(line.dropFirst(optionBulletPrefix.count))
                    if let sep = rest.range(of: optionDescriptionSeparator) {
                        let label = String(rest[..<sep.lowerBound])
                        let desc = String(rest[sep.upperBound...])
                        if label.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                            || desc.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                            return nil
                        }
                        options.append(Choice(id: options.count, label: label, description: desc))
                    } else {
                        if rest.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                            return nil
                        }
                        options.append(Choice(id: options.count, label: rest, description: nil))
                    }
                } else {
                    if seenOption { return nil }
                    promptLines.append(line)
                }
            }
            let prompt = promptLines.joined(separator: "\n")
            if prompt.dropFirst(prefix.count).trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                return nil
            }
            parsed.append(Block(id: index, header: nil, question: prompt, body: nil, bodyFormat: nil, options: options))
        }
        return parsed
    }

    private static func structured(_ qs: [Question]) -> [Block] {
        qs.enumerated().map { index, q in
            Block(
                id: index,
                header: q.header.flatMap { $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : $0 },
                question: q.question,
                body: q.body,
                bodyFormat: q.bodyFormat,
                options: q.options.enumerated().map { i, opt in
                    Choice(id: i, label: opt.label, description: opt.description.flatMap { $0.isEmpty ? nil : $0 })
                }
            )
        }
    }
}
