import SwiftUI
import PersonaWire

// What a personal Agent's conversation page draws (#41199): the words, and one collapsed line for the thinking, tool
// steps and background work between them (super rule 2). A block's JSON is never drawn, not even of a type this version
// does not know.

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

    /// What a tool answered is cut here: the whole of it is at the source.
    static let outputLimit = 2000

    var id: String
    var kind: Kind
    /// What it was about, in the source's words; "" when the block says nothing in words.
    var text: String
    var failed: Bool

    /// Nil for a block that is no step: words, a reaction, an attachment. `role` is the message's: all a "reasoning"
    /// message says is thinking, all a "tool" message says is a tool's answer.
    init?(_ block: PersonalAgentBlock, role: String, id: String) {
        let said: String
        switch block.type.replacingOccurrences(of: "_", with: "-") {
        case "text" where role == "reasoning" || role == "thinking", "thinking", "reasoning":
            kind = .thinking
            said = Self.words(block.text, block.summary)
        case "text" where role == "tool", "tool-result":
            kind = .output
            said = Self.words(block.text, block.summary)
        case "text", "attachment":
            return nil
        case "reaction" where !Self.words(block.emoji).isEmpty:
            return nil
        case "tool-call", "tool-use":
            kind = .call(block.name ?? "")
            said = Self.words(block.summary, ToolNaming.subject(block.raw["input"] ?? .null))
        case "background-task":
            kind = .background
            said = Self.words(block.summary, block.raw["label"]?.string, block.text)
        case "subagent":
            kind = .subagent
            said = Self.words(block.summary, block.raw["label"]?.string, block.text)
        default:
            kind = .other(block.type)
            said = Self.words(block.text, block.summary)
        }
        self.id = id
        text = kind == .output && said.count > Self.outputLimit ? String(said.prefix(Self.outputLimit)) + "…" : said
        failed = block.status == "failed" || block.status == "error"
    }

    /// The first of `candidates` that says something.
    private static func words(_ candidates: String?...) -> String {
        for case let candidate? in candidates {
            let trimmed = candidate.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty { return trimmed }
        }
        return ""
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
    /// before them. A text with nothing in it is left out.
    static func lines(of messages: [PersonalAgentMessage]) -> [PersonalAgentLine] {
        var out: [PersonalAgentLine] = []
        for message in messages {
            var words = message
            words.blocks = []
            var steps: [PersonalAgentStep] = []
            for (n, block) in message.blocks.enumerated() {
                if block.type == "text", (block.text ?? "").allSatisfy(\.isWhitespace) { continue }
                if let step = PersonalAgentStep(block, role: message.role, id: "\(message.id)#\(n)") {
                    steps.append(step)
                } else {
                    words.blocks.append(block)
                }
            }
            if !steps.isEmpty {
                if case .steps(id: let id, let earlier)? = out.last {
                    out[out.count - 1] = .steps(id: id, earlier + steps)
                } else {
                    out.append(.steps(id: message.id, steps))
                }
            }
            if !words.blocks.isEmpty { out.append(.words(words)) }
        }
        return out
    }
}

@MainActor extension PersonalAgentStep {
    /// Its name in the words the other chats use, and that it failed.
    var title: String {
        let name = switch kind {
        case .thinking: String(localized: "Thinking [Message Views a62acb]")
        case .call(let tool): tool.isEmpty ? String(localized: "Tool") : ToolPresentation.verb(tool)
        case .output: String(localized: "Tool Output")
        case .background: String(localized: "Background Task")
        case .subagent: String(localized: "Subagent [Session Overview]")
        case .other(let type): ToolNaming.humanize(type)
        }
        return failed ? name + " · " + String(localized: "Failed") : name
    }

    /// A run's collapsed line: the one step there is by its name, several by their number. What a tool answered belongs to
    /// its call and is not counted.
    static func summary(_ steps: [PersonalAgentStep]) -> String {
        let counted = steps.filter { $0.kind != .output }
        if counted.count > 1 { return String(localized: "\(counted.count) steps") }
        return (counted.first ?? steps.first)?.title ?? ""
    }
}

/// A run of steps as one line, collapsed until it is opened; then each step's name and words, to read and copy.
struct PersonalAgentStepsLine: View {
    let steps: [PersonalAgentStep]

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            DisclosureSection {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    ForEach(steps) { step in PersonalAgentStepRow(step: step) }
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

private struct PersonalAgentStepRow: View {
    let step: PersonalAgentStep

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            Text(step.title).font(Theme.Font.labelStrong)
            if !step.text.isEmpty {
                Text(step.text)
                    .font(step.kind == .output ? Theme.Font.label.monospaced() : Theme.Font.label)
                    .textSelection(.enabled)
            }
        }
        .foregroundStyle(.secondary)
    }
}
