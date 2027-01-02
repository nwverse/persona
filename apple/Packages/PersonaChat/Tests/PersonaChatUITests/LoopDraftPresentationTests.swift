import PersonaChatUI
import Testing
#if canImport(SwiftUI)
import SwiftUI
#endif

struct LoopDraftPresentationTests {
    @Test func onlyAMissingTaskMutesTheHint() {
        let help = LoopDraftPresentation(text: "Draft", missingTask: true)
        let task = LoopDraftPresentation(text: "Draft", missingTask: false)
        #expect(help.isMuted)
        #expect(!task.isMuted)
        #expect(help != task)
    }

    @Test func resolvedTextIsNotParsedOrTruncated() {
        let text = "  **Review** %@\n/loop 5m — 👋\n" + String(repeating: "task ", count: 100)
        for missing in [false, true] {
            let hint = LoopDraftPresentation(text: text, missingTask: missing)
            #expect(hint.text.utf8.elementsEqual(text.utf8))
        }
    }

    #if canImport(SwiftUI)
    @MainActor @Test func applePlatformsBuildBothRowStyles() {
        for missing in [false, true] {
            let hint = LoopDraftPresentation(text: "Review", missingTask: missing)
            let row = LoopDraftNote(hint: hint, icon: EmptyView(), tint: .accentColor, font: .body,
                                    spacing: 8, horizontalPadding: 12)
            _ = row.body
        }
    }
    #endif
}
