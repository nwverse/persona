import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Phase 3B (#40579): per-conversation standing notes (`GET/PUT /api/v1/assistant/directions/{id}[/notes]`),
/// knowledge-base project binding (`GET/PUT /api/v1/assistant/conversations/{id}/project`), 404 degradation on older
/// hubs, 409 `notes_changed` conflict recovery, and Settings deduplicated notes list covering pinned chats + directions.
@MainActor
struct ConversationNotesProjectTests {
    private static func session(
        _ id: String,
        title: String = "Chat",
        assistant: Bool = true,
        deleted: Bool = false,
        archived: Bool = false,
        space: String? = nil,
        origin: String? = nil
    ) throws -> Session {
        var obj: [String: Any] = [
            "machine_id": "box",
            "session_id": id,
            "title": title,
            "assistant": assistant,
            "status": "idle",
            "state": "idle",
            "deleted": deleted,
            "archived": archived,
        ]
        if let space { obj["space"] = space }
        if let origin { obj["origin"] = origin }
        let data = try JSONSerialization.data(withJSONObject: obj)
        return try JSON.decoder.decode(Session.self, from: data)
    }

    @Test func eligibilityCoversAnyActiveNonMainNonBuiltInAssistantConversation() throws {
        let ordinary = try Self.session("side-1")
        let main = try Self.session("main")
        let bg = try Self.session("bg")
        let archived = try Self.session("arch", archived: true)
        let deleted = try Self.session("del", deleted: true)
        let health = try Self.session("h1", space: "health")
        let aside = try Self.session("a1", origin: "aside")
        let inbox = try Self.session("i1", origin: "inbox")
        let task = try Self.session("t1", origin: "task")
        let coding = try Self.session("agent-1", assistant: false)

        #expect(ConversationNotesLogic.isEligible(ordinary, mainID: "main", backgroundSupervisor: "bg"))
        #expect(!ConversationNotesLogic.isEligible(main, mainID: "main", backgroundSupervisor: "bg"))
        #expect(!ConversationNotesLogic.isEligible(bg, mainID: "main", backgroundSupervisor: "bg"))
        #expect(!ConversationNotesLogic.isEligible(archived, mainID: "main", backgroundSupervisor: "bg"))
        #expect(!ConversationNotesLogic.isEligible(deleted, mainID: "main", backgroundSupervisor: "bg"))
        #expect(!ConversationNotesLogic.isEligible(health, mainID: "main", backgroundSupervisor: "bg"))
        #expect(!ConversationNotesLogic.isEligible(aside, mainID: "main", backgroundSupervisor: "bg"))
        #expect(!ConversationNotesLogic.isEligible(inbox, mainID: "main", backgroundSupervisor: "bg"))
        #expect(!ConversationNotesLogic.isEligible(task, mainID: "main", backgroundSupervisor: "bg"))
        #expect(!ConversationNotesLogic.isEligible(coding, mainID: "main", backgroundSupervisor: "bg"))
    }

    @Test func directionNotesReadDegrades404ToEmptyAndWriteHandles409Conflict() async throws {
        let hub = FakeHub()
        // Legacy hub / unmaterialized ordinary conversation returns 404 on GET -> empty notes.
        hub.on("GET", "/api/v1/assistant/directions/side-1") { _ in
            throw APIError(status: 404, message: "not found", fields: ["code": "direction_not_found"])
        }
        let empty = try await hub.client.directionNotes("side-1")
        #expect(empty.notes == "")
        #expect(empty.notesAt == nil)

        // First write sends explicit `"notes_at":null` and returns saved notes + timestamp verbatim.
        let savedAt = "2026-12-25T10:00:00.123Z"
        hub.on("PUT", "/api/v1/assistant/directions/side-1/notes",
               json: #"{"notes":"Keep replies concise.","notes_at":"\#(savedAt)"}"#)
        let saved = try await hub.client.saveDirectionNotes("side-1", notes: "Keep replies concise.", expectedAt: nil)
        #expect(saved.notes == "Keep replies concise.")
        #expect(saved.notesAt == savedAt)
        let firstBody = try #require(hub.sent("PUT", "/api/v1/assistant/directions/side-1/notes").first?.body)
        let firstJSON = try #require(try JSONSerialization.jsonObject(with: firstBody) as? [String: Any])
        #expect(firstJSON["notes"] as? String == "Keep replies concise.")
        #expect(firstJSON["notes_at"] is NSNull)

        // Concurrent edit returns 409 notes_changed -> parsed into DirectionNotesConflict with raw server notes_at.
        let serverAt = "2026-12-25T10:05:00.456Z"
        let conflictBody = Data(#"{"code":"notes_changed","error":"Notes changed elsewhere","notes":"Remote text","notes_at":"\#(serverAt)"}"#.utf8)
        hub.on("PUT", "/api/v1/assistant/directions/side-1/notes") { _ in
            throw APIError(
                status: 409,
                message: "Notes changed elsewhere",
                fields: ["code": "notes_changed"],
                rawBody: conflictBody
            )
        }
        do {
            _ = try await hub.client.saveDirectionNotes("side-1", notes: "Local draft", expectedAt: saved.notesAt)
            Issue.record("Expected DirectionNotesConflict")
        } catch let conflict as DirectionNotesConflict {
            #expect(conflict.message == "Notes changed elsewhere")
            #expect(conflict.serverNotes == "Remote text")
            #expect(conflict.serverNotesAt == serverAt)
        }
        let secondBody = try #require(hub.sent("PUT", "/api/v1/assistant/directions/side-1/notes").last?.body)
        let secondJSON = try #require(try JSONSerialization.jsonObject(with: secondBody) as? [String: Any])
        #expect(secondJSON["notes_at"] as? String == savedAt)
    }

    @Test func directionNotesWriteBodyPreservesMillisecondPrecisionForCAS() throws {
        let timestamp = "2026-12-24T10:15:30.123Z"
        let body = DirectionNotesWriteBody(notes: "Preserve ms", notesAt: timestamp, includeExpectedRevision: true)
        let data = try JSON.encoder.encode(body)
        let json = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        #expect(json["notes"] as? String == "Preserve ms")
        #expect(json["notes_at"] as? String == timestamp)

        let nilBody = DirectionNotesWriteBody(notes: "First write", notesAt: nil, includeExpectedRevision: true)
        let nilData = try JSON.encoder.encode(nilBody)
        let nilJSON = try #require(try JSONSerialization.jsonObject(with: nilData) as? [String: Any])
        #expect(nilJSON["notes_at"] is NSNull)
    }

    @Test func retryingFailedProjectLoadPreservesUnsavedDraftNotesAndActiveConflict() async throws {
        let hub = FakeHub()
        let initialAt = "2026-12-24T10:15:30.123Z"
        let conflictAt = "2026-12-24T10:16:45.789Z"
        hub.on("GET", "/api/v1/assistant/directions/chat-retry",
               json: #"{"id":"chat-retry","name":"Ops","notes":"Saved v1","notes_at":"\#(initialAt)","sessions":[]}"#)
        hub.on("GET", "/api/v1/assistant/conversations/chat-retry/project") { _ in
            throw APIError(status: 503, message: "Temporary outage")
        }
        hub.on("GET", "/api/v1/kb/projects",
               json: #"{"items":[{"kind":"projects","id":"ops","name":"Ops"}]}"#)

        let model = ConversationNotesProjectModel()
        await model.load(conversationID: "chat-retry", api: hub.client)
        #expect(model.notesStatus == .ready)
        #expect(model.baselineNotes == "Saved v1")
        #expect(model.baseNotesAt == initialAt)
        if case .failed = model.projectStatus {
            // expected initial project failure
        } else {
            Issue.record("Expected projectStatus to be .failed, got \(model.projectStatus)")
        }

        // User edits standing notes and hits a 409 notes_changed conflict.
        model.draftNotes = "Unsaved local draft"
        let conflictBody = Data(#"{"code":"notes_changed","error":"Updated elsewhere","notes":"Remote v2","notes_at":"\#(conflictAt)"}"#.utf8)
        hub.on("PUT", "/api/v1/assistant/directions/chat-retry/notes") { _ in
            throw APIError(status: 409, message: "Updated elsewhere", fields: ["code": "notes_changed"], rawBody: conflictBody)
        }
        #expect(await model.saveNotes() == false)
        #expect(model.draftNotes == "Unsaved local draft")
        #expect(model.notesConflict?.serverNotes == "Remote v2")
        #expect(model.notesConflict?.serverNotesAt == conflictAt)

        // Now project endpoint recovers and user taps Retry on the project section.
        hub.on("GET", "/api/v1/assistant/conversations/chat-retry/project",
               json: #"{"conversation_id":"chat-retry","project":"ops","name":"Ops"}"#)
        let notesGetsBeforeRetry = hub.sent("GET", "/api/v1/assistant/directions/chat-retry").count
        await model.retryProject(conversationID: "chat-retry", api: hub.client)

        #expect(model.projectStatus == .ready)
        #expect(model.projectView?.project == "ops")
        #expect(model.draftNotes == "Unsaved local draft")
        #expect(model.notesConflict?.serverNotes == "Remote v2")
        #expect(model.notesConflict?.serverNotesAt == conflictAt)
        #expect(hub.sent("GET", "/api/v1/assistant/directions/chat-retry").count == notesGetsBeforeRetry)

        // Forced reload while dirty/conflicted must also preserve draftNotes and notesConflict.
        await model.load(conversationID: "chat-retry", api: hub.client, force: true)
        #expect(model.draftNotes == "Unsaved local draft")
        #expect(model.notesConflict?.serverNotes == "Remote v2")
        #expect(model.notesConflict?.serverNotesAt == conflictAt)
    }

    @Test func modelLoadsSavesRecoversConflictAndBindsProject() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/directions/chat-1",
               json: #"{"id":"chat-1","name":"Trip","notes":"Initial","notes_at":"2026-12-25T08:00:00Z","sessions":[]}"#)
        hub.on("GET", "/api/v1/assistant/conversations/chat-1/project",
               json: #"{"conversation_id":"chat-1","project":"","suggestions":[{"project":"travel","name":"Travel"}]}"#)
        hub.on("GET", "/api/v1/kb/projects",
               json: #"{"items":[{"kind":"projects","id":"alpha","name":"Alpha"},{"kind":"projects","id":"travel","name":"Travel"}]}"#)

        let model = ConversationNotesProjectModel()
        await model.load(conversationID: "chat-1", api: hub.client)
        #expect(model.notesStatus == .ready)
        #expect(model.baselineNotes == "Initial")
        #expect(model.projectStatus == .ready)
        // Suggested project precedes alphabetically earlier non-suggested project.
        #expect(model.filteredProjectChoices.map(\.slug) == ["travel", "alpha"])

        // 409 conflict keeps user's draft and surfaces conflict recovery options.
        let conflictBody = Data(#"{"code":"notes_changed","error":"Conflict","notes":"Server v2","notes_at":"2026-12-25T09:00:00Z"}"#.utf8)
        hub.on("PUT", "/api/v1/assistant/directions/chat-1/notes") { _ in
            throw APIError(status: 409, message: "Conflict", fields: ["code": "notes_changed"], rawBody: conflictBody)
        }
        model.draftNotes = "My v2"
        #expect(await model.saveNotes() == false)
        #expect(model.notesConflict?.serverNotes == "Server v2")
        #expect(model.draftNotes == "My v2")

        // Overwrite succeeds with server's revision timestamp.
        hub.on("PUT", "/api/v1/assistant/directions/chat-1/notes",
               json: #"{"notes":"My v2","notes_at":"2026-12-25T09:01:00Z"}"#)
        #expect(await model.overwriteConflictNotes() == true)
        #expect(model.notesConflict == nil)
        #expect(model.baselineNotes == "My v2")

        // Project bind and unbind.
        hub.on("PUT", "/api/v1/assistant/conversations/chat-1/project",
               json: #"{"conversation_id":"chat-1","project":"travel","name":"Travel"}"#)
        #expect(await model.saveProject("travel") == true)
        #expect(model.projectView?.project == "travel")

        hub.on("PUT", "/api/v1/assistant/conversations/chat-1/project",
               json: #"{"conversation_id":"chat-1","project":""}"#)
        #expect(await model.saveProject("") == true)
        #expect(model.projectView?.project == "")
    }

    @Test func projectRouteCarriesSelectedManagerHeader() {
        #expect(APIClient.assistantRoute("/api/v1/assistant/conversations/c1/project", query: [:]))
        #expect(APIClient.assistantRoute("/api/v1/assistant/directions/c1/notes", query: [:]))
    }

    @Test func settingsListIncludesPinnedChatsAndActiveDirectionsWithoutDuplicates() throws {
        let chats = [
            try Self.session("main", title: "Main"),
            try Self.session("bg", title: "Supervisor"),
            try Self.session("pin-ordinary", title: "Trip Plan"),
            try Self.session("pin-and-dir", title: "Roadmap Chat"),
            try Self.session("dir-only", title: "Infra Ops"),
            try Self.session("archived-pin", title: "Archived", archived: true),
        ]
        let leaders: [APIClient.LeaderInfo] = [
            .init(id: "pin-and-dir", name: "Roadmap", ended: false, external: false, notes: "Keep weekly"),
            .init(id: "dir-only", name: "Infra", ended: false, external: false, notes: "SLO 99.9%"),
            .init(id: "outside-1", name: "External", ended: false, external: true),
            .init(id: "ended-dir", name: "Ended", ended: true, external: false),
        ]

        let entries = ConversationNotesLogic.settingsEntries(
            pinnedIDs: ["pin-ordinary", "pin-and-dir", "archived-pin", "main"],
            leaderIDs: ["pin-and-dir", "dir-only", "outside-1"],
            leaders: leaders,
            conversations: chats,
            directionNames: ["pin-and-dir": "Roadmap"],
            mainID: "main",
            backgroundSupervisor: "bg"
        )

        #expect(entries.map(\.id) == ["pin-ordinary", "pin-and-dir", "dir-only"])
        #expect(entries[0].title == "Trip Plan" && entries[0].isPinned && !entries[0].isDirection)
        #expect(entries[1].title == "Roadmap" && entries[1].isPinned && entries[1].isDirection && entries[1].notes == "Keep weekly")
        #expect(entries[2].title == "Infra" && !entries[2].isPinned && entries[2].isDirection && entries[2].notes == "SLO 99.9%")
    }
}
