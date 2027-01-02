import PersonaChatUI
import SwiftUI
import Testing
@testable import Persona

@MainActor struct ComposerLoopDraftHintTests {
    @Test func hintTracksTheLiveDraftWithoutEditingIt() throws {
        let draft = ComposerDraftState("/looping")
        let reader = ComposerLoopDraftHint(draft: draft)
        #expect(!draft.isLoopDraft)
        #expect(reader.presentation == nil)

        draft.sync("/loop 10m")
        let help: LoopDraftPresentation = try #require(reader.presentation)
        #expect(draft.isLoopDraft && help.isMuted)
        #expect(!help.text.isEmpty)
        _ = reader.body
        #expect(draft.text == "/loop 10m")

        draft.sync("/loop 10m Review the draft")
        let task = try #require(reader.presentation)
        #expect(draft.isLoopDraft && !task.isMuted)
        #expect(task.text.contains("Review the draft"))
        #expect(help.text != task.text)
        _ = reader.body
        #expect(draft.text == "/loop 10m Review the draft")

        draft.sync("")
        #expect(reader.presentation == nil)
        #expect(!draft.isLoopDraft)
    }
}
