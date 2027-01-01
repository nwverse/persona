import Foundation
import PersonaExtensionWire
import PersonaSettingsUI
import Testing
#if canImport(SwiftUI)
import SwiftUI
#endif

struct ExtensionMultiChoiceSelectionTests {
    private let field = ExtensionFieldComponent(kind: "multichoice", choices: [
        .init(value: "b", title: "Blue"), .init(value: "a/b", title: ""), .init(value: "c"),
    ], placeholder: "Pick a color")

    @Test func summaryUsesChoiceOrderAndFallsBackToTheValueForMissingTitles() {
        let selection = ExtensionMultiChoiceSelection(field: field, value: #"["c","old","a/b","b","b"]"#)
        let expected = ["Blue", "a/b", "c"].formatted(.list(type: .and, width: .narrow))
        #expect(selection.summary(emptySummary: "Empty") == expected)
    }

    @Test func placeholderPrecedesTheHostFallbackOnlyWhenNonempty() {
        for value in ["", "invalid", "[]", #"["old", 42]"#] {
            let selection = ExtensionMultiChoiceSelection(field: field, value: value)
            #expect(selection.summary(emptySummary: "Empty") == "Pick a color")
            var noHint = field
            noHint.placeholder = ""
            #expect(ExtensionMultiChoiceSelection(field: noHint, value: value).summary(emptySummary: "Empty") == "Empty")
        }
        let missing = ExtensionMultiChoiceSelection(field: .init(), value: #"["b"]"#)
        #expect(missing.summary(emptySummary: "Host text") == "Host text")
        #expect(missing.toggled("b", isOn: true) == "[]")
    }

    @Test func togglesApplyTheRequestedStateAndSerializeOnlyKnownValuesInChoiceOrder() {
        let selection = ExtensionMultiChoiceSelection(field: field, value: #"["c","old","c",null]"#)
        #expect(selection.toggled("c", isOn: true) == #"["c"]"#)
        #expect(selection.toggled("c", isOn: false) == "[]")
        #expect(selection.toggled("b", isOn: false) == #"["c"]"#)
        let next = selection.toggled("a/b", isOn: true)
        #expect(next == #"["a/b","c"]"#)
        #expect(ExtensionMultiChoiceSelection(field: field, value: next).toggled("b", isOn: true) == #"["b","a/b","c"]"#)
        #expect(ExtensionMultiChoiceSelection(field: field, value: "invalid").toggled("b", isOn: true) == #"["b"]"#)
    }

    #if canImport(SwiftUI)
    @MainActor @Test func applePlatformsBuildThePublicEditor() {
        let editor = ExtensionMultiChoiceField(field: field, label: "Colors", value: .constant("[]"),
                                              emptySummary: "Empty") { choice, isPicked, setPicked in
            Toggle(isOn: Binding(get: { @MainActor in isPicked(choice.value) },
                                 set: { @MainActor on in setPicked(choice.value, on) })) { Text(choice.value) }
        }
        _ = editor.body
    }
    #endif
}
