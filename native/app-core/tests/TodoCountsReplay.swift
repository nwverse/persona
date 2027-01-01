// Host adapter only. Compile this with the production TodoFiled definition and TodoCountsFallback.
import Foundation
import PersonaWire

private struct ListInput: Decodable {
    let rows: [Row]
}

private struct Row: Decodable {
    let id: String
    let partOf: String?
    let section: TodoListSection
    let closed: Bool
    let quiet: Bool
    let project: String?
    let reason: TodoReason?
    let askPresent: Bool?
    let supervisionNeedsUser: Bool?
    let deliveryOwner: Bool?
    let independentAsk: Bool?
    let forBriefing: Bool?

    var filed: TodoFiled {
        TodoFiled(id: id, section: section, closed: closed, rank: 0, inactive: false, byView: true,
                  quiet: quiet, partOf: partOf, project: project, asks: [], reason: reason ?? .rest,
                  askPresent: askPresent ?? false, supervisionNeedsUser: supervisionNeedsUser ?? false,
                  deliveryOwner: deliveryOwner ?? false, independentAsk: independentAsk ?? false, forBriefing: forBriefing)
    }
}

private struct ResultRow: Encodable {
    let counts: TodoCounts
    let projects: [String: Int]
}

@main enum Replay {
    static func main() throws {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let lists = try decoder.decode([ListInput].self, from: FileHandle.standardInput.readDataToEndOfFile())
        let results = lists.map { list in
            let rows = list.rows.map(\.filed)
            return ResultRow(counts: TodoCountsFallback.counts(rows), projects: TodoCountsFallback.needsYouByProject(rows))
        }
        FileHandle.standardOutput.write(try JSONEncoder().encode(results))
    }
}
