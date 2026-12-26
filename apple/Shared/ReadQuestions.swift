import Foundation

/// Read-only question blocks parsed from either multiple structured `Question` items or the flattened multi-question
/// text `orcahost` sends for installed apps (`"1. Q\n• Choice — desc\n\n2. Q2\n• Choice"`, #41220; mirrors web's
/// `readQuestions` in `CardBlockedLine.tsx`).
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

    static func parse(_ questions: [Question]?) -> [Block] {
        let qs = questions ?? []
        if qs.count > 1 {
            return structured(qs)
        }
        if qs.count == 1, qs[0].options.isEmpty, qs[0].question.contains("\n") {
            let rawBlocks = splitBlankLines(qs[0].question)
            let parsed: [Block] = rawBlocks.enumerated().map { index, block in
                let lines = block.split(separator: "\n", omittingEmptySubsequences: true)
                    .map { $0.trimmingCharacters(in: .whitespaces) }
                    .filter { !$0.isEmpty }
                var options: [Choice] = []
                var qLines: [String] = []
                for line in lines {
                    if line.hasPrefix("• ") {
                        let rest = String(line.dropFirst(2))
                        if let sep = rest.range(of: " — ") {
                            let label = String(rest[..<sep.lowerBound])
                            let desc = String(rest[sep.upperBound...])
                            options.append(Choice(id: options.count, label: label, description: desc.isEmpty ? nil : desc))
                        } else {
                            options.append(Choice(id: options.count, label: rest, description: nil))
                        }
                    } else {
                        qLines.append(line)
                    }
                }
                return Block(id: index, header: nil, question: qLines.joined(separator: "\n"),
                             body: nil, bodyFormat: nil, options: options)
            }
            if parsed.count > 1 || parsed.contains(where: { !$0.options.isEmpty }) {
                return parsed
            }
        }
        return structured(qs)
    }

    static func isMulti(_ questions: [Question]?) -> Bool {
        parse(questions).count > 1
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

    private static func splitBlankLines(_ text: String) -> [String] {
        let normalized = text.replacingOccurrences(of: "\r\n", with: "\n")
        var blocks: [String] = []
        var current: [String] = []
        for line in normalized.split(separator: "\n", omittingEmptySubsequences: false) {
            if line.trimmingCharacters(in: .whitespaces).isEmpty {
                if !current.isEmpty {
                    blocks.append(current.joined(separator: "\n"))
                    current.removeAll()
                }
            } else {
                current.append(String(line))
            }
        }
        if !current.isEmpty {
            blocks.append(current.joined(separator: "\n"))
        }
        return blocks
    }

    private static func structured(_ qs: [Question]) -> [Block] {
        qs.enumerated().map { index, q in
            Block(
                id: index,
                header: q.header.flatMap { $0.isEmpty ? nil : $0 },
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
