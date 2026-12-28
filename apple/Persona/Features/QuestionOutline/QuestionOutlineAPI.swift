import Foundation
import PersonaWire

/// The question outline's routes (#45454, `assistantwire.RouteOverviewOutline*`). Only called while Settings › Labs ›
/// Question outline is on; answers are decoded off the main actor.
extension APIClient {
    static let outlinePath = "/api/v1/assistant/overview-outline"

    private static func outlineNode(_ id: String, _ tail: String = "") -> String {
        "\(outlinePath)/nodes/\(TodosLogic.pathComponent(id))\(tail)"
    }

    /// The device's time zone, which stamps today's date on an added row and buckets days.
    private static var outlineZone: [String: String] {
        let zone = TimeZone.current.identifier
        return zone.isEmpty ? [:] : ["tz": zone]
    }

    private func decodedOffMain<T: Decodable & Sendable>(_ data: Data, as: T.Type = T.self) async throws -> T {
        try await Task.detached(priority: .userInitiated) { try JSON.decoder.decode(T.self, from: data) }.value
    }

    func outline(_ scope: OutlineScope, view: OutlineView) async throws -> OutlineAnswer {
        let data = try await request("GET", Self.outlinePath, query: scope.query(view: view, timeZone: TimeZone.current.identifier),
                                     repeated: scope.directionItems)
        return try await decodedOffMain(data)
    }

    func addOutlineNode(_ body: OutlineNodeAddBody) async throws -> OutlineNode {
        try await decodedOffMain(try await request("POST", "\(Self.outlinePath)/nodes", query: Self.outlineZone, body: body))
    }

    func editOutlineNode(_ id: String, _ body: OutlineNodeEditBody) async throws -> OutlineNode {
        try await decodedOffMain(try await request("PATCH", Self.outlineNode(id), body: body))
    }

    /// Acknowledges a row (read), or takes that back (unread).
    func ackOutlineNode(_ id: String, read: Bool) async throws -> OutlineNode {
        try await decodedOffMain(try await request(read ? "POST" : "DELETE", Self.outlineNode(id, "/ack")))
    }

    /// Clears a row from the outline, or restores it (Undo, the Cleared tab).
    func clearOutlineNode(_ id: String, cleared: Bool) async throws {
        _ = try await request("POST", Self.outlineNode(id, cleared ? "/clear" : "/restore"), body: [String: String]())
    }

    func clearReadOutline(_ body: OutlineClearReadBody) async throws {
        _ = try await request("POST", "\(Self.outlinePath)/clear-read", body: body)
    }

    func outlinePromptConfig(scope: String) async throws -> OutlinePromptConfig {
        try await getDecodedOffMain("\(Self.outlinePath)/prompt-config", query: ["scope": scope], as: OutlinePromptConfig.self)
    }

    func setOutlinePromptConfig(_ body: OutlinePromptConfigBody) async throws -> OutlinePromptConfig {
        try await decodedOffMain(try await request("PUT", "\(Self.outlinePath)/prompt-config", body: body))
    }

    func resetOutlinePromptConfig(scope: String) async throws -> OutlinePromptConfig {
        try await decodedOffMain(try await request("DELETE", "\(Self.outlinePath)/prompt-config", query: ["scope": scope]))
    }
}
