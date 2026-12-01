import Foundation
import PersonaWire

/// The weekly review's hub routes (docs/assistant/weekly-review.md "API"), on the default manager; their bodies are the
/// generated wire types (schema/wire/weekly-review.schema.json).
extension APIClient {
    func weeklyReviews() async throws -> WeeklyReviewList {
        try await manager(nil).getDecodedOffMain("/api/v1/weekly-reviews")
    }

    func weeklyReview(_ id: WeeklyReviewID) async throws -> WeeklyReview {
        try await manager(nil).getDecodedOffMain("/api/v1/weekly-reviews/" + Self.pathSegment(id.rawValue))
    }

    /// Prepares the last seven days now: the hub answers at once with the review as preparing.
    func startWeeklyReview() async throws -> WeeklyReview {
        try await manager(nil).post("/api/v1/weekly-reviews", as: WeeklyReview.self)
    }

    func weeklyReviewSettings() async throws -> WeeklyReviewSettings {
        try await manager(nil).get("/api/v1/weekly-review/settings")
    }

    /// The whole settings object; the hub answers the settings now in force.
    func saveWeeklyReviewSettings(_ settings: WeeklyReviewSettings) async throws -> WeeklyReviewSettings {
        let data = try await manager(nil).request("PUT", "/api/v1/weekly-review/settings", body: settings)
        return try JSON.decoder.decode(WeeklyReviewSettings.self, from: data)
    }

    /// One path segment, percent-encoded (an id is `2026-W49`; anything else is encoded rather than trusted).
    nonisolated static func pathSegment(_ raw: String) -> String {
        raw.addingPercentEncoding(withAllowedCharacters: .alphanumerics.union(CharacterSet(charactersIn: "-_"))) ?? raw
    }
}
