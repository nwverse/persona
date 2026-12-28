import Foundation
import PersonaWire

/// Permanent host-owned Health read-only history & export contract (#41753, part of #38391).
///
/// Mirrors `server/internal/healthhost/history/history.go` and `web/src/lib/health-history.ts` so stored
/// intake, strength, and archive sample records remain browsable and exportable even when the Health
/// extension is disabled, uninstalled with data retained, or absent in a core-only build.
nonisolated enum HealthHistory {
    static let maxLimit = 1000
    static let defaultLimit = 50
    static let maxSampleTypes = 200
    static let exportTimeout: TimeInterval = 120

    enum Dataset: String, CaseIterable, Identifiable, Hashable, Sendable, Codable {
        case intake
        case strength
        case samples

        var id: String { rawValue }

        var fallbackExportFilename: String {
            "health-\(rawValue)-history.ndjson"
        }
    }

    /// Mirrors `assistantwire.HealthIntakeRow`.
    struct IntakeRow: Decodable, Sendable, Equatable, Identifiable {
        var id: String
        var kind: String
        var amount: Double
        var at: String
        var note: String
        var seq: Int64
        var createdAt: String
        var deletedAt: String?

        var stableKey: String { "\(seq):\(id)" }

        private enum CodingKeys: String, CodingKey {
            case id, kind, amount, at, note, seq
            case createdAt = "created_at"
            case deletedAt = "deleted_at"
        }
    }

    /// Mirrors `assistantwire.HealthStrengthHistoryRow`.
    struct StrengthRow: Decodable, Sendable, Equatable, Identifiable {
        var id: String
        var exercise: String
        var exerciseName: String
        var weight: Double
        var reps: Int
        var warmup: Bool
        var at: String
        var workoutID: String?
        var draftID: String?
        var workoutStart: String?
        var workoutEnd: String?
        var seq: Int64
        var createdAt: String
        var deletedAt: String?

        var stableKey: String { "\(seq):\(id)" }

        private enum CodingKeys: String, CodingKey {
            case id, exercise, weight, reps, warmup, at, seq
            case exerciseName = "exercise_name"
            case workoutID = "workout_id"
            case draftID = "draft_id"
            case workoutStart = "workout_start"
            case workoutEnd = "workout_end"
            case createdAt = "created_at"
            case deletedAt = "deleted_at"
        }
    }

    /// Mirrors `assistantwire.HealthArchiveAssociation`.
    struct ArchiveAssociation: Decodable, Sendable, Equatable {
        var uuid: String
        var type: String
    }

    /// Mirrors `assistantwire.HealthArchiveSample`.
    struct ArchiveSampleRow: Decodable, Sendable, Equatable, Identifiable {
        var seq: Int64
        var op: String
        var uuid: String
        var revision: Int
        var type: String
        var kind: String?
        var start: String?
        var end: String?
        var tz: String?
        var tzSource: String?
        var value: Double?
        var valueLabel: String?
        var unit: String
        var sourceBundleID: String
        var sourceName: String
        var sourceVersion: String
        var associations: [ArchiveAssociation]?
        var stream: String?
        var generation: Int
        var receivedAt: String?
        var deletedAt: String?
        var reason: String?

        var id: String { stableKey }
        var stableKey: String { "\(seq):\(uuid)" }

        private enum CodingKeys: String, CodingKey {
            case seq, op, uuid, revision, type, kind, start, end, tz, value, unit, associations, stream, generation, reason
            case tzSource = "tz_source"
            case valueLabel = "value_label"
            case sourceBundleID = "source_bundle_id"
            case sourceName = "source_name"
            case sourceVersion = "source_version"
            case receivedAt = "received_at"
            case deletedAt = "deleted_at"
        }

        init(
            seq: Int64,
            op: String = "upsert",
            uuid: String,
            revision: Int = 0,
            type: String,
            kind: String? = nil,
            start: String? = nil,
            end: String? = nil,
            tz: String? = nil,
            tzSource: String? = nil,
            value: Double? = nil,
            valueLabel: String? = nil,
            unit: String = "",
            sourceBundleID: String = "",
            sourceName: String = "",
            sourceVersion: String = "",
            associations: [ArchiveAssociation]? = nil,
            stream: String? = nil,
            generation: Int = 0,
            receivedAt: String? = nil,
            deletedAt: String? = nil,
            reason: String? = nil
        ) {
            self.seq = seq
            self.op = op
            self.uuid = uuid
            self.revision = revision
            self.type = type
            self.kind = kind
            self.start = start
            self.end = end
            self.tz = tz
            self.tzSource = tzSource
            self.value = value
            self.valueLabel = valueLabel
            self.unit = unit
            self.sourceBundleID = sourceBundleID
            self.sourceName = sourceName
            self.sourceVersion = sourceVersion
            self.associations = associations
            self.stream = stream
            self.generation = generation
            self.receivedAt = receivedAt
            self.deletedAt = deletedAt
            self.reason = reason
        }

        init(from decoder: any Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            seq = try c.decodeIfPresent(Int64.self, forKey: .seq) ?? 0
            let decodedOp = try c.decodeIfPresent(String.self, forKey: .op) ?? ""
            op = decodedOp.isEmpty ? "upsert" : decodedOp
            uuid = try c.decodeIfPresent(String.self, forKey: .uuid) ?? ""
            revision = try c.decodeIfPresent(Int.self, forKey: .revision) ?? 0
            type = try c.decodeIfPresent(String.self, forKey: .type) ?? ""
            kind = try c.decodeIfPresent(String.self, forKey: .kind)
            start = try c.decodeIfPresent(String.self, forKey: .start)
            end = try c.decodeIfPresent(String.self, forKey: .end)
            tz = try c.decodeIfPresent(String.self, forKey: .tz)
            tzSource = try c.decodeIfPresent(String.self, forKey: .tzSource)
            value = try c.decodeIfPresent(Double.self, forKey: .value)
            valueLabel = try c.decodeIfPresent(String.self, forKey: .valueLabel)
            unit = try c.decodeIfPresent(String.self, forKey: .unit) ?? ""
            sourceBundleID = try c.decodeIfPresent(String.self, forKey: .sourceBundleID) ?? ""
            sourceName = try c.decodeIfPresent(String.self, forKey: .sourceName) ?? ""
            sourceVersion = try c.decodeIfPresent(String.self, forKey: .sourceVersion) ?? ""
            associations = try c.decodeIfPresent([ArchiveAssociation].self, forKey: .associations)
            stream = try c.decodeIfPresent(String.self, forKey: .stream)
            generation = try c.decodeIfPresent(Int.self, forKey: .generation) ?? 0
            receivedAt = try c.decodeIfPresent(String.self, forKey: .receivedAt)
            deletedAt = try c.decodeIfPresent(String.self, forKey: .deletedAt)
            reason = try c.decodeIfPresent(String.self, forKey: .reason)
        }
    }

    /// Mirrors `server/internal/healthhost/history/history.go` `pageBody[T]`.
    struct Page<Row: Decodable & Sendable & Equatable>: Decodable, Sendable, Equatable {
        var changes: [Row]
        var next: String
        var hasMore: Bool
        var highWater: String?

        private enum CodingKeys: String, CodingKey {
            case changes, next
            case hasMore = "has_more"
            case highWater = "high_water"
        }

        init(changes: [Row], next: String, hasMore: Bool, highWater: String? = nil) {
            self.changes = changes
            self.next = next
            self.hasMore = hasMore
            self.highWater = highWater
        }

        init(from decoder: any Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            changes = try c.decodeIfPresent([Row].self, forKey: .changes) ?? []
            let rawNext = try c.decodeIfPresent(String.self, forKey: .next)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            next = rawNext.isEmpty ? "0" : rawNext
            hasMore = try c.decodeIfPresent(Bool.self, forKey: .hasMore) ?? false
            let rawHighWater = try c.decodeIfPresent(String.self, forKey: .highWater)?.trimmingCharacters(in: .whitespacesAndNewlines)
            highWater = rawHighWater?.isEmpty == false ? rawHighWater : nil
        }

        func normalized(fallbackAfter: String?) -> Page<Row> {
            var copy = self
            if copy.next == "0", let fallback = HealthHistory.normalizeCursor(fallbackAfter) {
                copy.next = fallback
            }
            return copy
        }
    }

    struct Query: Equatable, Sendable {
        /// Exclusive sequence cursor (`after >= 0`).
        var after: String?
        /// Maximum rows per page (`1...1000`).
        var limit: Int?
        /// Sample type filters (applied to `.samples` only).
        var types: [String]?
        /// Optional explicit manager override; nil or matching `defaultManager` strictly targets the default manager.
        var manager: String?
        /// Optional default manager ID used to collapse an explicit default override back to header suppression.
        var defaultManager: String?

        init(
            after: String? = nil,
            limit: Int? = nil,
            types: [String]? = nil,
            manager: String? = nil,
            defaultManager: String? = nil
        ) {
            self.after = after
            self.limit = limit
            self.types = types
            self.manager = manager
            self.defaultManager = defaultManager
        }
    }

    struct ExportResult: Equatable, Sendable {
        var dataset: Dataset
        var filename: String
        var fileURL: URL
        var byteCount: Int64
        var recordCount: Int
    }

    /// Incremental O(1)-memory counter for non-empty NDJSON lines over raw UTF-8 bytes.
    struct NDJSONLineCounter: Sendable {
        private var lineHasNonWhitespace = false
        private(set) var count = 0

        mutating func consume(_ byte: UInt8) {
            if byte == 0x0A { // '\n'
                if lineHasNonWhitespace {
                    count += 1
                    lineHasNonWhitespace = false
                }
            } else if byte != 0x0D && byte != 0x20 && byte != 0x09 { // '\r', ' ', '\t'
                lineHasNonWhitespace = true
            }
        }

        mutating func consume<S: Sequence>(_ bytes: S) where S.Element == UInt8 {
            for byte in bytes {
                consume(byte)
            }
        }

        mutating func finish() -> Int {
            if lineHasNonWhitespace {
                count += 1
                lineHasNonWhitespace = false
            }
            return count
        }
    }

    static func defaultExportDirectory() -> URL {
        FileManager.default.temporaryDirectory
            .appending(path: "persona-health-history-exports", directoryHint: .isDirectory)
    }

    static func path(for dataset: Dataset, export: Bool = false) -> String {
        "/api/v1/assistant/health/history/\(dataset.rawValue)\(export ? "/export" : "")"
    }

    static func normalizeCursor(_ raw: String?) -> String? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines),
              !trimmed.isEmpty,
              trimmed.allSatisfy(\.isASCII),
              trimmed.allSatisfy(\.isNumber) else {
            return nil
        }
        return trimmed
    }

    static func normalizeLimit(_ raw: Int?) -> String? {
        guard let raw else { return nil }
        let clamped = min(maxLimit, max(1, raw))
        return String(clamped)
    }

    static func normalizeSampleTypes(_ raw: [String]?) -> String? {
        guard let raw, !raw.isEmpty else { return nil }
        var cleaned: [String] = []
        cleaned.reserveCapacity(min(raw.count, maxSampleTypes))
        for item in raw {
            let trimmed = item.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty {
                cleaned.append(trimmed)
                if cleaned.count >= maxSampleTypes { break }
            }
        }
        return cleaned.isEmpty ? nil : cleaned.joined(separator: ",")
    }

    /// Builds query parameters for `/api/v1/assistant/health/history/<dataset>[/export]`.
    /// Always sets `space=health` so `APIClient` never attaches the sidebar's shown assistant manager.
    static func queryParameters(for dataset: Dataset, query: Query = Query()) -> [String: String] {
        var params: [String: String] = ["space": Session.healthSpace]
        if let after = normalizeCursor(query.after), after != "0" {
            params["after"] = after
        }
        if let limit = normalizeLimit(query.limit) {
            params["limit"] = limit
        }
        if dataset == .samples, let types = normalizeSampleTypes(query.types) {
            params["types"] = types
        }
        return params
    }

    /// Resolves the manager ID to pass to `APIClient.manager(_:)`.
    /// Returns nil when targeting the default manager (omitted, blank, or matching `defaultManager`),
    /// guaranteeing strict default-manager isolation without sending `X-Persona-Manager`.
    static func effectiveManager(manager: String?, defaultManager: String? = nil) -> String? {
        let cleanManager = manager?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let cleanDefault = defaultManager?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard !cleanManager.isEmpty else { return nil }
        if !cleanDefault.isEmpty, cleanManager == cleanDefault { return nil }
        return cleanManager
    }

    /// Extracts a safe filename from `Content-Disposition`, rejecting traversal, separators, and control characters.
    static func parseExportFilename(contentDisposition: String?, dataset: Dataset) -> String {
        let fallback = dataset.fallbackExportFilename
        guard let contentDisposition, !contentDisposition.isEmpty else { return fallback }
        let candidate: String?
        if let quotedRange = contentDisposition.range(of: #"filename="([^"]+)""#, options: [.regularExpression, .caseInsensitive]) {
            let matched = contentDisposition[quotedRange]
            if let firstQuote = matched.firstIndex(of: "\""), let lastQuote = matched.lastIndex(of: "\""), firstQuote < lastQuote {
                candidate = String(matched[matched.index(after: firstQuote)..<lastQuote])
            } else {
                candidate = nil
            }
        } else if let bareRange = contentDisposition.range(of: #"filename=([^\s;]+)"#, options: [.regularExpression, .caseInsensitive]) {
            let matched = contentDisposition[bareRange]
            if let eq = matched.firstIndex(of: "=") {
                candidate = String(matched[matched.index(after: eq)...])
            } else {
                candidate = nil
            }
        } else {
            candidate = nil
        }
        guard let raw = candidate?.trimmingCharacters(in: .whitespacesAndNewlines),
              !raw.isEmpty,
              raw.count <= 180,
              raw != ".",
              raw != "..",
              !raw.contains("/"),
              !raw.contains("\\"),
              !raw.contains(".."),
              !raw.unicodeScalars.contains(where: { $0.value < 0x20 || $0.value == 0x7F }) else {
            return fallback
        }
        return raw
    }

    static func countNDJSONLines(_ data: Data) -> Int {
        guard !data.isEmpty else { return 0 }
        var counter = NDJSONLineCounter()
        counter.consume(data)
        return counter.finish()
    }

    static func formatSampleType(_ raw: String) -> String {
        let cleaned = raw.replacingOccurrences(of: "_", with: " ").trimmingCharacters(in: .whitespacesAndNewlines)
        guard let first = cleaned.first else { return "" }
        return first.uppercased() + cleaned.dropFirst()
    }

    static func appendUnique<Row>(
        existing: [Row],
        incoming: [Row],
        key: (Row) -> String
    ) -> [Row] {
        var seen = Set<String>()
        seen.reserveCapacity(existing.count + incoming.count)
        var out: [Row] = []
        out.reserveCapacity(existing.count + incoming.count)
        for row in existing {
            seen.insert(key(row))
            out.append(row)
        }
        for row in incoming {
            let id = key(row)
            if seen.insert(id).inserted {
                out.append(row)
            }
        }
        return out
    }
}

extension APIClient {
    private func healthHistoryClient(for query: HealthHistory.Query) -> APIClient {
        manager(HealthHistory.effectiveManager(manager: query.manager, defaultManager: query.defaultManager))
    }

    func healthHistoryPage<Row: Decodable & Sendable & Equatable>(
        _ dataset: HealthHistory.Dataset,
        query: HealthHistory.Query = .init(),
        as type: Row.Type = Row.self
    ) async throws -> HealthHistory.Page<Row> {
        let path = HealthHistory.path(for: dataset, export: false)
        let params = HealthHistory.queryParameters(for: dataset, query: query)
        let page: HealthHistory.Page<Row> = try await healthHistoryClient(for: query).get(path, query: params)
        return page.normalized(fallbackAfter: query.after)
    }

    func healthIntakeHistory(query: HealthHistory.Query = .init()) async throws -> HealthHistory.Page<HealthHistory.IntakeRow> {
        try await healthHistoryPage(.intake, query: query, as: HealthHistory.IntakeRow.self)
    }

    func healthStrengthHistory(query: HealthHistory.Query = .init()) async throws -> HealthHistory.Page<HealthHistory.StrengthRow> {
        try await healthHistoryPage(.strength, query: query, as: HealthHistory.StrengthRow.self)
    }

    func healthSamplesHistory(query: HealthHistory.Query = .init()) async throws -> HealthHistory.Page<HealthHistory.ArchiveSampleRow> {
        try await healthHistoryPage(.samples, query: query, as: HealthHistory.ArchiveSampleRow.self)
    }

    /// Streams an NDJSON export directly to disk inside `directory` off the main actor without buffering the full
    /// archive in memory (Apple Perf P1 & P11), pruning older temporary exports to keep disk usage bounded.
    @concurrent func exportHealthHistory(
        _ dataset: HealthHistory.Dataset,
        query: HealthHistory.Query = .init(),
        toDirectory directory: URL? = nil
    ) async throws -> HealthHistory.ExportResult {
        let dir = directory ?? HealthHistory.defaultExportDirectory()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let stagingURL = dir.appending(path: "\(UUID().uuidString).part")
        var moved = false
        defer {
            if !moved {
                try? FileManager.default.removeItem(at: stagingURL)
            }
        }

        let path = HealthHistory.path(for: dataset, export: true)
        let params = HealthHistory.queryParameters(for: dataset, query: query)
        let streamed = try await healthHistoryClient(for: query).streamGetToFile(
            path,
            query: params,
            to: stagingURL,
            headers: ["Content-Disposition"],
            timeout: HealthHistory.exportTimeout,
            countNDJSONLines: true
        )
        let contentDisposition = streamed.headers.first { $0.key.caseInsensitiveCompare("Content-Disposition") == .orderedSame }?.value
        let filename = HealthHistory.parseExportFilename(contentDisposition: contentDisposition, dataset: dataset)

        // Prune stale temporary exports to keep disk usage bounded (P11), skipping our staging file.
        if let existing = try? FileManager.default.contentsOfDirectory(
            at: dir,
            includingPropertiesForKeys: [.contentModificationDateKey],
            options: [.skipsHiddenFiles]
        ) {
            let candidates = existing.filter { $0.lastPathComponent != stagingURL.lastPathComponent }
            if candidates.count >= 6 {
                let sorted = candidates.sorted { lhs, rhs in
                    let a = (try? lhs.resourceValues(forKeys: [.contentModificationDateKey]).contentModificationDate) ?? .distantPast
                    let b = (try? rhs.resourceValues(forKeys: [.contentModificationDateKey]).contentModificationDate) ?? .distantPast
                    return a < b
                }
                for old in sorted.prefix(max(0, sorted.count - 5)) {
                    try? FileManager.default.removeItem(at: old)
                }
            }
        }

        let target = dir.appending(path: filename)
        if FileManager.default.fileExists(atPath: target.path) {
            try? FileManager.default.removeItem(at: target)
        }
        try FileManager.default.moveItem(at: stagingURL, to: target)
        moved = true
        return HealthHistory.ExportResult(
            dataset: dataset,
            filename: filename,
            fileURL: target,
            byteCount: streamed.byteCount,
            recordCount: streamed.lineCount
        )
    }
}
