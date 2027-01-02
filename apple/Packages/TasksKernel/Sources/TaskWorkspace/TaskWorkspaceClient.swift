import Foundation
import PersonaWire
import TasksKernel

public actor TaskWorkspaceClient {
    public nonisolated let manager: TaskManagerID
    private let transport: TaskTransport
    private let prefix = ["modules", "task-workspace"]

    public init(transport: TaskTransport, manager: TaskManagerID) {
        self.transport = transport
        self.manager = manager
    }

    public func board(query: TaskWorkspaceBoardQuery = .init()) async throws -> TodoBoardProjection {
        try await transport.request(prefix + ["board"], manager: manager, query: query.queryItems)
            .decode(TodoBoardProjection.self)
    }

    public func reorganize(_ input: TaskWorkspaceReorganizeRequest) async throws -> TaskWorkspaceReorganizeResult {
        let body = try JSONEncoder().encode(input)
        return try await transport.request(prefix + ["reorganize"], method: "POST", manager: manager, body: body)
            .decode(TaskWorkspaceReorganizeResult.self)
    }

    /// Read the complete lightweight OKR/metrics snapshot for one direction.
    public func directionOKR(directionID: ConversationID) async throws -> DirectionOKRSnapshot {
        try await transport.request(
            prefix + ["directions", directionID.rawValue, "okr"],
            manager: manager
        ).decode(DirectionOKRSnapshot.self)
    }

    /// Read one page of progress notes for a key result.
    public func directionOKRNotes(
        directionID: ConversationID,
        request: DirectionOKRPageRequest
    ) async throws -> DirectionOKRPage<DirectionOKRNote> {
        try await directionOKRPage(directionID: directionID, request: request)
    }

    /// Read one page of metric readings.
    public func directionOKRPoints(
        directionID: ConversationID,
        request: DirectionOKRPageRequest
    ) async throws -> DirectionOKRPage<DirectionOKRMetricPoint> {
        try await directionOKRPage(directionID: directionID, request: request)
    }

    /// Read the manager-scoped all-directions OKR overview.
    public func directionOKROverview() async throws -> [DirectionOKROverviewItem] {
        let response = try await transport.request(
            prefix + ["okr", "overview"],
            manager: manager
        ).decode(DirectionOKROverviewResponse.self)
        return response.items
    }

    private func directionOKRPage<Item: Decodable & Sendable>(
        directionID: ConversationID,
        request: DirectionOKRPageRequest
    ) async throws -> DirectionOKRPage<Item> {
        try await transport.request(
            prefix + ["directions", directionID.rawValue, "okr"],
            manager: manager,
            query: request.queryItems
        ).decode(DirectionOKRPage<Item>.self)
    }
}
