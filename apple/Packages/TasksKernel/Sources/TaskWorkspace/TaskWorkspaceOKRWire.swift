import Foundation
import PersonaWire
import TasksKernel

// MARK: - Direction OKR reads

/// Read query for `GET /api/v1/modules/task-workspace/directions/{id}/okr`.
/// The full snapshot is read without an ID filter. A KR ID reads only its notes page; a metric ID reads only its points page.
public struct DirectionOKRPageRequest: Equatable, Sendable {
    public let krID: String?
    public let metricID: String?
    public let cursor: String?
    public let limit: Int?

    public init(
        krID: String? = nil,
        metricID: String? = nil,
        cursor: String? = nil,
        limit: Int? = nil
    ) {
        self.krID = NonEmptyString.normalize(krID)
        self.metricID = NonEmptyString.normalize(metricID)
        self.cursor = NonEmptyString.normalize(cursor)
        if let limit, (1...100).contains(limit) {
            self.limit = limit
        } else {
            self.limit = nil
        }
    }

    var queryItems: [URLQueryItem] {
        var items: [URLQueryItem] = []
        if let krID {
            items.append(URLQueryItem(name: "kr_id", value: krID))
        }
        if let metricID {
            items.append(URLQueryItem(name: "metric_id", value: metricID))
        }
        if let cursor {
            items.append(URLQueryItem(name: "cursor", value: cursor))
        }
        if let limit {
            items.append(URLQueryItem(name: "limit", value: String(limit)))
        }
        return items
    }
}

/// Returns true when the direction OKR endpoint is missing, disabled, or its record store is unavailable.
/// Such a Hub must keep the direction task and chat UI working and simply hide the OKR card.
public func isDirectionOKRUnavailable(_ error: any Error) -> Bool {
    guard let requestError = error as? TaskRequestError else { return false }
    guard case .http(let status, let code, _) = requestError else { return false }
    if status == 404 || status == 501 || status == 503 {
        return true
    }
    return code == "storage_unavailable"
        || code == "direction_not_found"
        || code == "not_found"
        || code == "unavailable"
}

// MARK: - Snapshot models

/// The server-owned status of a key result. The client never derives status from tasks, notes or metrics.
public enum DirectionOKRKRStatus: UnknownFallbackEnum, Sendable {
    case met
    case partial
    case notMet
    case paused
    case unknown(String)

    public init?(knownWireValue value: String) {
        switch value {
        case "met": self = .met
        case "partial": self = .partial
        case "not_met": self = .notMet
        case "paused": self = .paused
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    public var isKnown: Bool {
        if case .unknown = self { return false }
        return true
    }
}

public struct DirectionOKRKeyResult: Decodable, Sendable, Identifiable {
    public let id: String
    public let title: String
    public let scale: String?
    public let status: DirectionOKRKRStatus?
    public let criteria: [String]
    public let linkedTaskIDs: [String]

    private enum CodingKeys: String, CodingKey {
        case id, title, scale, status, criteria
        case linkedTaskIDs = "linked_task_ids"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        title = try c.decode(String.self, forKey: .title)
        scale = try c.decodeIfPresent(String.self, forKey: .scale)
        status = try c.decodeIfPresent(DirectionOKRKRStatus.self, forKey: .status)
        criteria = Self.stringArray(c, forKey: .criteria)
        linkedTaskIDs = DirectionOKRModel.uniqueIDs(Self.stringArray(c, forKey: .linkedTaskIDs))
    }

    private static func stringArray(_ c: KeyedDecodingContainer<CodingKeys>, forKey key: CodingKeys) -> [String] {
        (try? c.decodeIfPresent([String].self, forKey: key)) ?? []
    }
}

public struct DirectionOKRRecord: Decodable, Sendable {
    public let directionID: String
    public let revision: UInt64
    public let enabled: Bool
    public let objective: String
    public let guardrails: [String]
    public let outOfScope: [String]
    public let keyResults: [DirectionOKRKeyResult]
    public let updatedAt: Date?

    private enum CodingKeys: String, CodingKey {
        case directionID = "direction_id"
        case revision, enabled, objective, guardrails
        case outOfScope = "out_of_scope"
        case keyResults = "key_results"
        case updatedAt = "updated_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        directionID = (try? c.decodeIfPresent(String.self, forKey: .directionID)) ?? ""
        revision = (try? c.decodeIfPresent(UInt64.self, forKey: .revision)) ?? 0
        enabled = (try? c.decodeIfPresent(Bool.self, forKey: .enabled)) ?? false
        objective = (try? c.decodeIfPresent(String.self, forKey: .objective)) ?? ""
        guardrails = Self.stringArray(c, forKey: .guardrails)
        outOfScope = Self.stringArray(c, forKey: .outOfScope)
        keyResults = (try? c.decodeIfPresent([DirectionOKRKeyResult].self, forKey: .keyResults)) ?? []
        updatedAt = try c.decodeIfPresent(Date.self, forKey: .updatedAt)
    }

    private static func stringArray(_ c: KeyedDecodingContainer<CodingKeys>, forKey key: CodingKeys) -> [String] {
        (try? c.decodeIfPresent([String].self, forKey: key)) ?? []
    }
}

public struct DirectionOKRNote: Decodable, Sendable, Identifiable {
    public let id: String
    public let directionID: String
    public let krID: String
    public let text: String
    public let at: Date?

    private enum CodingKeys: String, CodingKey {
        case id
        case directionID = "direction_id"
        case krID = "kr_id"
        case text, at
    }
}

public struct DirectionOKRMetric: Decodable, Sendable, Identifiable {
    public let id: String
    public let title: String
    public let unit: String?
    public let baseline: Double?
    public let target: Double?

    private enum CodingKeys: String, CodingKey {
        case id, title, unit, baseline, target
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        title = try c.decode(String.self, forKey: .title)
        unit = try c.decodeIfPresent(String.self, forKey: .unit)
        baseline = DirectionOKRMetric.optionalFiniteDouble(c, forKey: .baseline)
        target = DirectionOKRMetric.optionalFiniteDouble(c, forKey: .target)
    }

    private static func optionalFiniteDouble(_ c: KeyedDecodingContainer<CodingKeys>, forKey key: CodingKeys) -> Double? {
        guard let value = try? c.decodeIfPresent(Double.self, forKey: key), value.isFinite else {
            return nil
        }
        return value
    }
}

public struct DirectionOKRMetricPoint: Decodable, Sendable, Identifiable {
    public let id: String
    public let directionID: String
    public let metricID: String
    /// Zero is a real reading and must survive decoding.
    public let value: Double
    public let at: Date?
    public let order: UInt64?
    public let note: String?

    private enum CodingKeys: String, CodingKey {
        case id
        case directionID = "direction_id"
        case metricID = "metric_id"
        case value, at, order, note
    }

    public init(
        id: String,
        directionID: String,
        metricID: String,
        value: Double,
        at: Date?,
        order: UInt64?,
        note: String?
    ) {
        self.id = id
        self.directionID = directionID
        self.metricID = metricID
        self.value = value
        self.at = at
        self.order = order
        self.note = note
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        directionID = (try? c.decodeIfPresent(String.self, forKey: .directionID)) ?? ""
        metricID = try c.decode(String.self, forKey: .metricID)
        value = try c.decode(Double.self, forKey: .value)
        at = try c.decodeIfPresent(Date.self, forKey: .at)
        order = try c.decodeIfPresent(UInt64.self, forKey: .order)
        note = try c.decodeIfPresent(String.self, forKey: .note)
    }
}

public struct DirectionOKRMetricTable: Decodable, Sendable {
    public let title: String?
    public let columns: [String]
    public let rows: [[String]]

    private enum CodingKeys: String, CodingKey {
        case title, columns, rows
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        title = try c.decodeIfPresent(String.self, forKey: .title)
        columns = (try? c.decodeIfPresent([String].self, forKey: .columns)) ?? []
        rows = (try? c.decodeIfPresent([[String]].self, forKey: .rows)) ?? []
    }
}

public struct DirectionOKRMetrics: Decodable, Sendable {
    public let directionID: String
    public let revision: UInt64
    public let enabled: Bool
    public let metrics: [DirectionOKRMetric]
    public let table: DirectionOKRMetricTable?
    public let updatedAt: Date?

    private enum CodingKeys: String, CodingKey {
        case directionID = "direction_id"
        case revision, enabled, metrics, table
        case updatedAt = "updated_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        directionID = (try? c.decodeIfPresent(String.self, forKey: .directionID)) ?? ""
        revision = (try? c.decodeIfPresent(UInt64.self, forKey: .revision)) ?? 0
        enabled = (try? c.decodeIfPresent(Bool.self, forKey: .enabled)) ?? false
        metrics = (try? c.decodeIfPresent([DirectionOKRMetric].self, forKey: .metrics)) ?? []
        table = try c.decodeIfPresent(DirectionOKRMetricTable.self, forKey: .table)
        updatedAt = try c.decodeIfPresent(Date.self, forKey: .updatedAt)
    }
}

public struct DirectionOKRPage<Item: Decodable & Sendable>: Decodable, Sendable {
    public let items: [Item]
    public let nextCursor: String?

    private enum CodingKeys: String, CodingKey {
        case items
        case nextCursor = "next_cursor"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        items = (try? c.decodeIfPresent([Item].self, forKey: .items)) ?? []
        do {
            let cursor = try c.decodeIfPresent(String.self, forKey: .nextCursor)
            nextCursor = cursor?.isEmpty == false ? cursor : nil
        } catch {
            nextCursor = nil
        }
    }
}

public struct DirectionOKRSnapshot: Decodable, Sendable {
    public let directionID: String
    public let okr: DirectionOKRRecord?
    public let notes: [String: DirectionOKRPage<DirectionOKRNote>]
    public let metrics: DirectionOKRMetrics?
    public let points: [String: DirectionOKRPage<DirectionOKRMetricPoint>]
    public let legacyChanged: Bool

    private enum CodingKeys: String, CodingKey {
        case directionID = "direction_id"
        case okr, notes, metrics, points
        case legacyChanged = "legacy_changed"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        directionID = (try? c.decodeIfPresent(String.self, forKey: .directionID)) ?? ""
        okr = try c.decodeIfPresent(DirectionOKRRecord.self, forKey: .okr)
        notes = (try? c.decodeIfPresent([String: DirectionOKRPage<DirectionOKRNote>].self, forKey: .notes)) ?? [:]
        metrics = try c.decodeIfPresent(DirectionOKRMetrics.self, forKey: .metrics)
        points = (try? c.decodeIfPresent([String: DirectionOKRPage<DirectionOKRMetricPoint>].self, forKey: .points)) ?? [:]
        legacyChanged = (try? c.decodeIfPresent(Bool.self, forKey: .legacyChanged)) ?? false
    }
}

// MARK: - All-directions overview

public struct DirectionOKROverviewKeyResult: Decodable, Sendable, Identifiable {
    public let id: String
    public let title: String
    public let scale: String?
    public let status: DirectionOKRKRStatus?

    private enum CodingKeys: String, CodingKey {
        case id, title, scale, status
    }
}

public struct DirectionOKROverviewItem: Decodable, Sendable, Identifiable {
    public var id: String { directionID }
    public let directionID: String
    public let directionName: String
    public let objective: String
    public let keyResults: [DirectionOKROverviewKeyResult]
    public let updatedAt: Date?
    public let legacyChanged: Bool

    private enum CodingKeys: String, CodingKey {
        case directionID = "direction_id"
        case directionName = "direction_name"
        case objective
        case keyResults = "key_results"
        case updatedAt = "updated_at"
        case legacyChanged = "legacy_changed"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        directionID = try c.decode(String.self, forKey: .directionID)
        directionName = (try? c.decodeIfPresent(String.self, forKey: .directionName)) ?? directionID
        objective = (try? c.decodeIfPresent(String.self, forKey: .objective)) ?? ""
        keyResults = (try? c.decodeIfPresent([DirectionOKROverviewKeyResult].self, forKey: .keyResults)) ?? []
        updatedAt = try c.decodeIfPresent(Date.self, forKey: .updatedAt)
        legacyChanged = (try? c.decodeIfPresent(Bool.self, forKey: .legacyChanged)) ?? false
    }
}

public struct DirectionOKROverviewResponse: Decodable, Sendable {
    public let items: [DirectionOKROverviewItem]

    private enum CodingKeys: String, CodingKey { case items }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        items = (try? c.decodeIfPresent([DirectionOKROverviewItem].self, forKey: .items)) ?? []
    }
}

// MARK: - Pure ordering and merge helpers

public enum DirectionOKRModel {
    /// Appends only IDs not already present, preserving the first page's canonical order.
    public static func mergeByID<Item: Identifiable>(existing: [Item], incoming: [Item]) -> [Item] where Item.ID == String {
        var seen = Set(existing.map(\.id))
        var merged = existing
        for item in incoming where seen.insert(item.id).inserted {
            merged.append(item)
        }
        return merged
    }

    /// Notes are newest first. Notes without a timestamp keep the server's relative position.
    public static func sortedNotes(_ notes: [DirectionOKRNote]) -> [DirectionOKRNote] {
        notes.sorted { lhs, rhs in
            switch (lhs.at, rhs.at) {
            case (let left?, let right?):
                return left > right || (left == right && lhs.id < rhs.id)
            case (nil, .some):
                return false
            case (.some, nil):
                return true
            case (nil, nil):
                return false
            }
        }
    }

    /// Canonical reading order matches the server's descending scan: timed readings first, then legacy order-only readings.
    public static func orderedPoints(_ points: [DirectionOKRMetricPoint]) -> [DirectionOKRMetricPoint] {
        points.sorted { lhs, rhs in
            switch (lhs.at, rhs.at) {
            case (let left?, let right?):
                return left > right || (left == right && lhs.id < rhs.id)
            case (.some, nil):
                return true
            case (nil, .some):
                return false
            case (nil, nil):
                if let leftOrder = lhs.order, let rightOrder = rhs.order {
                    return leftOrder > rightOrder || (leftOrder == rightOrder && lhs.id < rhs.id)
                }
                if lhs.order != nil { return true }
                if rhs.order != nil { return false }
                return lhs.id < rhs.id
            }
        }
    }

    public static func latestPoint(in points: [DirectionOKRMetricPoint]) -> DirectionOKRMetricPoint? {
        orderedPoints(points).first
    }

    public static func chartValues(_ points: [DirectionOKRMetricPoint]) -> [Double] {
        orderedPoints(points).reversed().map(\.value)
    }

    /// Padded y-axis domain for the chart, derived once alongside the cached values (P4: no filter/min/max in body).
    public static func chartDomain(for values: [Double]) -> (lower: Double, upper: Double) {
        let finite = values.filter(\.isFinite)
        let minimum = finite.min() ?? 0
        let maximum = finite.max() ?? 1
        let pad = maximum == minimum ? max(abs(minimum), 1) : (maximum - minimum) * 0.1
        return (minimum - pad, maximum + pad)
    }

    /// Short stable placeholder for a task the current workspace projection does not know.
    public static func shortTaskID(_ id: String) -> String {
        let trimmed = id.trimmingCharacters(in: .whitespacesAndNewlines)
        // Split on both underscores and hyphens: `split("_").last` alone always returns the whole hyphenated id.
        let bare = trimmed.split { $0 == "_" || $0 == "-" }.last.map(String.init) ?? trimmed
        let tail = String(bare.suffix(8))
        return tail.isEmpty ? String(trimmed.suffix(8)) : tail
    }

    /// Preserves the first occurrence of each ID (hub payloads may repeat a `linked_task_ids` entry, while the
    /// SwiftUI row list keys rows by ID).
    public static func uniqueIDs(_ ids: [String]) -> [String] {
        var seen = Set<String>()
        return ids.filter { seen.insert($0).inserted }
    }

    /// Columns to render. A table without a header still carries rows, so the widest row determines the grid.
    public static func tableColumnCount(_ table: DirectionOKRMetricTable) -> Int {
        max(table.columns.count, table.rows.map(\.count).max() ?? 0)
    }
}