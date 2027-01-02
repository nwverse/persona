// Compiled on the host with the production scroll codec, generated wire types and the
// non-UI sections and wait methods from TodoDueSections.swift. Only row identity is read.
import Foundation

private struct Visibility: Decodable {
    let groups: [TodoBoardDueGroup]
    let items: [Item]
    let narrowed: Bool
    struct Item: Decodable { let id: String }
}

private struct Wait: Decodable {
    let boundary_ms: Int?
    let now_ms: Int
    let tried: Int
}

private struct Input: Decodable {
    let hex: [String]
    let join: [Visibility]
    let wait: [Wait]
}

private struct SectionResult: Encodable {
    let key: String
    let ids: [String]
    let count: Int
}

private struct Decoded: Encodable {
    var error: String?
    var hex: String?
    var kind, phase, momentum: UInt8?
    var dy, dx: Double?

    static func read(_ text: String) throws -> Decoded {
        let bytes = stride(from: 0, to: text.count, by: 2).map { i in
            let start = text.index(text.startIndex, offsetBy: i)
            return UInt8(text[start ..< text.index(start, offsetBy: 2)], radix: 16)!
        }
        do {
            let r = try ScrollRecord.decode(bytes)
            let encoded = r.encoded().map { String(format: "%02x", $0) }.joined()
            // Unlike the node, the helper passes these through. Report that fact, not a made-up Swift error.
            if !r.dy.isFinite || !r.dx.isFinite { return Decoded(hex: encoded) }
            return Decoded(hex: encoded, kind: r.kind.rawValue, phase: r.phase.rawValue, momentum: r.momentum.rawValue,
                           dy: Double(r.dy), dx: Double(r.dx))
        } catch let error as ScrollRecord.DecodeError {
            switch error {
            case .length: return Decoded(error: "length")
            case .type: return Decoded(error: "type")
            case .version: return Decoded(error: "version")
            case .kind: return Decoded(error: "kind")
            case .phase: return Decoded(error: "phase")
            case .momentum: return Decoded(error: "momentum")
            }
        }
    }
}

private struct Output: Encodable {
    let decode: [Decoded]
    let join: [[SectionResult]]
    let wait: [Int?]
}

@main enum DueScrollReplay {
    static func main() throws {
        let input = try JSONDecoder().decode(Input.self, from: FileHandle.standardInput.readDataToEndOfFile())
        let sections = input.join.map { row in
            let shown = Dictionary(row.items.map { ($0.id, $0.id) }, uniquingKeysWith: { first, _ in first })
            return TodoDueGroups.sections(TodoBoardDue(groups: row.groups), shown: shown, narrowed: row.narrowed).map {
                SectionResult(key: $0.key.rawValue, ids: $0.todos, count: $0.count)
            }
        }
        let waits = input.wait.map { row -> Int? in
            guard let boundary = row.boundary_ms, row.tried < TodoDueGroups.tries else { return nil }
            let moment = Date(timeIntervalSince1970: Double(boundary) / 1000)
            let now = Date(timeIntervalSince1970: Double(row.now_ms) / 1000)
            return Int((1000 * TodoDueGroups.wait(until: moment, now: now, tried: row.tried)).rounded())
        }
        let output = Output(decode: try input.hex.map(Decoded.read), join: sections, wait: waits)
        FileHandle.standardOutput.write(try JSONEncoder().encode(output))
    }
}
