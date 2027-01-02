import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit

/// Compact floating quote editor modal: title, close button, selected excerpt, multi-line text input,
/// `FieldMicButton` voice dictation, optional destructive Remove Quote button when editing an existing quote,
/// and green circular submit arrow. Dismisses via tapping outside or the top-right close button, and scrolls
/// cleanly inside constrained viewports.
struct InlineCustomCommentModal: View {
    var draft: InlineCommentDraft
    var menu: MessageMenu
    @State private var note: String
    @State private var dictation = Dictation()
    @FocusState private var fieldFocused: Bool

    init(draft: InlineCommentDraft, menu: MessageMenu) {
        self.draft = draft
        self.menu = menu
        _note = State(initialValue: draft.initialNote)
    }

    private var trimmed: String { note.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var canSubmit: Bool { !trimmed.isEmpty }
    private var excerpt: String {
        draft.quoted
            .split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
            .joined(separator: " ")
    }

    var body: some View {
        GeometryReader { geo in
            let cardWidth = min(Theme.InlineComment.modalMaxWidth, max(0, geo.size.width - 2 * Theme.Space.l))
            let sideWidth = max(Theme.Space.l, (geo.size.width - cardWidth) / 2)
            ZStack {
                Theme.InlineComment.modalScrim
                    .ignoresSafeArea()

                ScrollView(.vertical, showsIndicators: false) {
                    VStack(spacing: Theme.Space.flush) {
                        dismissCatcher
                            .frame(minHeight: Theme.Space.l)

                        HStack(spacing: Theme.Space.flush) {
                            dismissCatcher
                                .frame(width: sideWidth)

                            VStack(alignment: .leading, spacing: Theme.Space.m) {
                                HStack(alignment: .center, spacing: Theme.Space.s) {
                                    Text(draft.editingCommentID == nil
                                         ? String(localized: "Quote")
                                         : String(localized: "Edit Quote [Inline Quote]"))
                                        .font(Theme.Font.heading)
                                        .foregroundStyle(.primary)
                                        .lineLimit(1)

                                    Spacer(minLength: Theme.Space.s)

                                    Button(action: dismiss) {
                                        ThemedIcon(Theme.Icon.close)
                                            .font(Theme.Font.captionStrong)
                                            .foregroundStyle(.secondary)
                                            .scaledFrame(width: Theme.Size.wellS, height: Theme.Size.wellS)
                                            .background(Theme.Fill.well, in: .circle)
                                            .tapTargetFrame()
                                            .contentShape(.circle)
                                    }
                                    .buttonStyle(.plain)
                                    .accessibilityLabel(String(localized: "Close"))
                                    .accessibilityIdentifier("inline-quote-close")
                                }

                                if !excerpt.isEmpty {
                                    Text(excerpt)
                                        .font(Theme.Font.secondary)
                                        .foregroundStyle(.secondary)
                                        .lineLimit(2)
                                }

                                VStack(alignment: .leading, spacing: Theme.Space.s) {
                                    TextField(
                                        String(localized: "Add a quote note… [Inline Quote]"),
                                        text: $note,
                                        axis: .vertical
                                    )
                                    .font(Theme.Font.body)
                                    .lineLimit(2...5)
                                    .focused($fieldFocused)
                                    .frame(minHeight: Theme.InlineComment.modalInputMinHeight, alignment: .topLeading)
                                    .accessibilityIdentifier("inline-quote-input")

                                    HStack(spacing: Theme.Space.s) {
                                        if let editingID = draft.editingCommentID {
                                            Button(role: .destructive) {
                                                removeEditingQuote(id: editingID)
                                            } label: {
                                                HStack(spacing: Theme.Space.xs) {
                                                    ThemedIcon(Theme.Icon.delete)
                                                        .font(Theme.Font.captionStrong)
                                                    Text("Remove Quote [Inline Quote]")
                                                        .font(Theme.Font.captionStrong)
                                                        .lineLimit(1)
                                                }
                                                .foregroundStyle(Theme.danger)
                                                .tapTargetFrame()
                                                .contentShape(.rect)
                                            }
                                            .buttonStyle(.plain)
                                            .accessibilityIdentifier("inline-quote-remove")
                                        }

                                        Spacer(minLength: Theme.Space.flush)

                                        FieldMicButton(dictation: dictation, text: $note, id: "inline-quote-mic")
                                            .font(Theme.Font.heading)
                                            .foregroundStyle(dictation.isListening ? Theme.accent : .secondary)
                                            .tapTargetFrame()

                                        Button(action: submit) {
                                            ThemedIcon(Theme.Icon.send)
                                                .font(Theme.Font.bodyHeavy)
                                                .foregroundStyle(canSubmit ? Theme.onSolid : .secondary)
                                                .scaledFrame(width: Theme.Size.wellM, height: Theme.Size.wellM)
                                                .background(canSubmit ? Theme.positive : Theme.Fill.chip, in: .circle)
                                                .tapTargetFrame()
                                                .contentShape(.circle)
                                        }
                                        .buttonStyle(.plain)
                                        .disabled(!canSubmit)
                                        .accessibilityLabel(String(localized: "Submit Quote [Inline Quote]"))
                                        .accessibilityIdentifier("inline-quote-submit")
                                    }
                                }
                                .padding(Theme.Space.m)
                                .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
                            }
                            .padding(Theme.Space.l)
                            .frame(width: cardWidth)
                            .layoutPriority(1)
                            .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
                            .shadow(color: Theme.Fill.scrim, radius: Theme.Space.l, y: Theme.Space.s)
                            .accessibilityIdentifier("inline-quote-modal")

                            dismissCatcher
                                .frame(width: sideWidth)
                        }

                        dismissCatcher
                            .frame(minHeight: Theme.Space.l)
                    }
                    .frame(maxWidth: .infinity, minHeight: geo.size.height)
                }
                .scrollBounceBehavior(.basedOnSize)
            }
        }
        .accessibilityAddTraits(.isModal)
        .accessibilityAction(.escape) { dismiss() }
        .onAppear {
            DispatchQueue.main.async {
                fieldFocused = true
            }
        }
        .onDisappear { dictation.stop() }
    }

    private var dismissCatcher: some View {
        Color.clear
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .contentShape(.rect)
            .onTapGesture { dismiss() }
            .accessibilityElement()
            .accessibilityLabel(String(localized: "Close"))
            .accessibilityAddTraits(.isButton)
            .accessibilityAction { dismiss() }
    }

    private func dismiss() {
        dictation.stop()
        fieldFocused = false
        Keyboard.dismiss()
        menu.endInlineSelection()
    }

    private func removeEditingQuote(id: UUID) {
        dictation.stop()
        fieldFocused = false
        Keyboard.dismiss()
        Haptics.tap()
        menu.deleteInlineComment(id: id)
    }

    private func submit() {
        guard canSubmit else { return }
        dictation.stop()
        fieldFocused = false
        Haptics.success()
        menu.commitInlineComment(draft: draft, note: trimmed)
    }
}
#endif
