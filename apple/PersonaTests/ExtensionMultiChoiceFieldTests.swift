import Foundation
import PersonaExtensionWire
import PersonaSettingsUI
import SwiftUI
import Testing
@testable import Persona

@MainActor @Suite(.serialized) struct ExtensionMultiChoiceFieldTests {
    @Test func labelsAndIdentityMatchTheHostChoicePicker() {
        let choices = [ExtensionChoice(value: "a", title: "Alpha"), .init(value: "b", title: ""), .init(value: "c")]
        let field = ExtensionFieldComponent(kind: "multichoice", choices: choices)
        let selection = ExtensionMultiChoiceSelection(field: field, value: #"["c","b","a"]"#)
        #expect(choices.map(\.id) == choices.map(\.value))
        #expect(selection.summary(emptySummary: "Empty") == choices.map(\.label).formatted(.list(type: .and, width: .narrow)))
    }

    @Test func cancelKeepsTheDraftAndSaveSendsItOnceInChoiceOrder() async throws {
        let socket = ExtensionPageStreamTests.Socket()
        let connection = socket.connect()
        let page = ExtensionViewModel(plugin: "example", ui: "form", context: .here().forPage(),
                                      deps: .init(api: { nil }, connection: { connection }))
        defer { page.cancelConfirmation(); page.stream?.close(); connection.disconnect() }
        page.setVisible(true)
        let request = try #require(socket.request?["request_id"]?.string)
        let items = #"""
        [{"type":"field","key":"days","name":"days","kind":"multichoice","label":"Days",
          "choices":[{"value":"a","title":"First"},{"value":"b","title":"Second"}]},
         {"type":"button","key":"save","title":"Save","action":{"id":"submit","submit":true,"confirm":"Save?"}}]
        """#
        socket.emit(#"{"type":"extension_ui_stream","kind":"snapshot","manager":"owner","request_id":"\#(request)","snapshot":{"protocol":1,"session":"session","epoch":"epoch","version":1,"root_key":"page","view":{"sections":[{"key":"main","items":\#(items)}]}}}"#)
        let section = try #require(page.view?.sections.first)
        let field = try #require(section.items.first?.field)
        let save = try #require(section.items.last?.action)
        let revision = try #require(page.stream?.displayedRevision)
        let draft = Binding(get: { @MainActor in page.fieldValue(field) },
                            set: { @MainActor text in page.edit(field, to: text) })
        let editor = ExtensionMultiChoiceField(field: field, label: field.label, value: draft,
                                              emptySummary: "Empty", row: extensionMultiChoiceRow)
        _ = editor.body
        for key in ["b", "a"] {
            draft.wrappedValue = ExtensionMultiChoiceSelection(field: field, value: draft.wrappedValue).toggled(key, isOn: true)
        }
        let expected = #"["a","b"]"#
        #expect(page.submitted == ["days": expected])
        let cancel = Task { await page.prepared(save, displayed: revision)() }
        try await waitFor { page.confirmation != nil }
        #expect(page.confirmation?.chosen == ["days": expected])
        page.cancelConfirmation()
        #expect(await cancel.value.cancelled)
        #expect(draft.wrappedValue == expected)
        #expect(!socket.sent.contains { $0["request"]?["request"]?.string == "event" })

        let submit = Task { await page.prepared(save, displayed: revision)() }
        try await waitFor { page.confirmation != nil }
        page.approveConfirmation()
        try await waitFor { socket.request?["request"]?.string == "event" }
        let event = try #require(socket.request?["interaction"]?["event_id"]?.string)
        #expect(socket.request?["interaction"]?["value"]?["days"] == .string(expected))
        #expect(socket.sent.filter { $0["request"]?["request"]?.string == "event" }.count == 1)
        socket.receipt(event)
        socket.delta()
        #expect(await submit.value.toast == "Once")
    }

    private func waitFor(_ ready: () -> Bool) async throws {
        let deadline = ContinuousClock.now + .seconds(5)
        while !ready() && ContinuousClock.now < deadline { await Task.yield() }
        try #require(ready())
    }
}
