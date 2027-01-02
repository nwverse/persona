import PersonaWire
import SwiftUI

/// What the owner wrote while Persona was working, and the answer it got beside that work, or the direction lead that has
/// it (#52083, docs/assistant/assistant.md "Front lane"; the web's `FrontLaneLine`). The message is in no transcript: this
/// line is its one copy. `conversation` is the chat it was written in.
struct FrontLaneLine: View {
    var receipt: FrontLaneReceipt
    var conversation: String
    var group: String

    var body: some View {
        if let lead = receipt.lead, lead.state == .returned {
            // The message itself is further down, as the main conversation got it.
            Text("Taken back from \(lead.title) and sent to Persona")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .frame(maxWidth: .infinity)
                .padding(.horizontal, Theme.Space.xl)
                .accessibilityIdentifier("frontLane.returned")
        } else {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                Text(receipt.said)
                    .font(Theme.Font.body)
                    .foregroundStyle(Theme.userBubbleText)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.s)
                    .background(Theme.userBubbleFill, in: .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
                    .frame(maxWidth: .infinity, alignment: .trailing)
                    .padding(.leading, Theme.Space.xxl)
                    .accessibilityIdentifier("frontLane.said")
                if let lead = receipt.lead {
                    FrontLaneLeadRow(receipt: receipt, lead: lead, conversation: conversation, group: group)
                } else {
                    answer
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private var answer: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(Answered.plainMarkdown(receipt.answer))
                .font(Theme.Font.body)
                .foregroundStyle(.primary)
                .fixedSize(horizontal: false, vertical: true)
            Label("Answered while Persona was working", systemImage: Theme.Icon.time)
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("frontLane.answer")
    }
}

/// "Handed to <lead> · <what it is doing with it>": the lead's name opens its conversation, and while the lead has not
/// taken the message, Send to Persona instead gives it to the main conversation.
struct FrontLaneLeadRow: View {
    var receipt: FrontLaneReceipt
    var lead: FrontLaneReceipt.Lead
    var conversation: String
    var group: String

    var body: some View {
        let model = AppModel.shared
        let leadChat = model.assistantConversationKey(lead.id, group: group)
        let here = model.assistantConversationKey(conversation, group: group)
        VStack(alignment: .leading, spacing: Theme.Space.flush) {
            if let leadChat {
                Button { model.openAssistantConversation(leadChat) } label: { line(tint: Theme.accent) }
                    .buttonStyle(.plain)
                    .accessibilityHint(Text("Opens its conversation"))
                    .accessibilityIdentifier("frontLane.lead")
            } else {
                line(tint: .secondary)
                    .accessibilityIdentifier("frontLane.lead")
            }
            if receipt.canTakeBack, let here {
                let taking = model.isTakingBack(receipt, in: here)
                Button { model.takeBackFromLead(receipt, in: here) } label: {
                    Text("Send to Persona instead")
                        .font(Theme.Font.captionMedium)
                        .foregroundStyle(taking ? Color.secondary : Theme.accent)
                        .tapTargetHeight(alignment: .leading)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(taking)
                .accessibilityIdentifier("frontLane.takeBack")
            }
        }
    }

    private func line(tint: Color) -> some View {
        Label {
            Text(verbatim: Self.words(lead))
                .multilineTextAlignment(.leading)
                .fixedSize(horizontal: false, vertical: true)
        } icon: {
            ThemedIcon(Theme.Icon.routeToTask)
        }
        .font(Theme.Font.caption)
        .foregroundStyle(tint)
        .tapTargetHeight(alignment: .leading)
        .contentShape(.rect)
    }

    /// The line's words: who has it and, while the hand-over is remembered, what became of it.
    static func words(_ lead: FrontLaneReceipt.Lead) -> String {
        let handed = String(localized: "Handed to \(lead.title)")
        guard let status = status(lead) else { return handed }
        return handed + " · " + status
    }

    /// nil once the hand-over is forgotten, and for a state this build does not know: the line then names the lead alone.
    static func status(_ lead: FrontLaneReceipt.Lead) -> String? {
        switch lead.state {
        case .waiting:
            switch lead.waits {
            case .busy: return String(localized: "it is working and takes this next")
            case .offline: return String(localized: "its computer is offline")
            case nil: return String(localized: "waiting for it to start")
            }
        case .handed: return String(localized: "working on it, the result comes back here")
        case .answered: return String(localized: "the result is in this chat")
        case .refused: return String(localized: "it could not take this, so Persona has it")
        case .returned, nil: return nil
        }
    }
}
