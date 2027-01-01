import Foundation
import PersonaWire
import Testing

struct SessionIdentityTests {
    @Test func defaultGroupKeysAreWhatTheyWere() throws {
        let key = SessionKey(machineID: "mac", sessionID: "s1")
        #expect(key.path == "mac/s1")
        #expect(SessionKey(path: "mac/s1") == key)
        #expect(SessionKey(path: "|mac/s1") == key)
        #expect(key.machineRef == MachineRef(path: "mac"))
        #expect(key.machineRef.path == "mac")

        // Session keys omit hubGroup, but machine filters encode the empty group.
        let old = Data(#"{"machineID":"mac","sessionID":"s1"}"#.utf8)
        let machine = Data(#"{"group":"","id":"mac"}"#.utf8)
        #expect(try JSON.sortedEncoder.encode(key) == old)
        #expect(try JSON.sortedEncoder.encode(key.machineRef) == machine)
        let decoded = try JSONDecoder().decode(SessionKey.self, from: old)
        #expect(decoded == key && decoded.group.isEmpty && decoded.hubGroup == nil)
        #expect(try JSONDecoder().decode(MachineRef.self, from: machine) == key.machineRef)
    }

    @Test func anotherGroupsKeysCarryIt() throws {
        let key = SessionKey(group: "g1", machineID: "mac", sessionID: "s1")
        #expect(key.path == "g1|mac/s1")
        #expect(SessionKey(path: "g1|mac/s1") == key)
        #expect(key.machineRef == MachineRef(group: "g1", id: "mac"))
        #expect(key.machineRef.path == "g1|mac")
        #expect(MachineRef(path: "g1|mac") == key.machineRef)
        #expect(key != SessionKey(machineID: "mac", sessionID: "s1"))

        let session = Data(#"{"hubGroup":"g1","machineID":"mac","sessionID":"s1"}"#.utf8)
        let machine = Data(#"{"group":"g1","id":"mac"}"#.utf8)
        #expect(try JSON.sortedEncoder.encode(key) == session)
        #expect(try JSON.sortedEncoder.encode(key.machineRef) == machine)
        #expect(try JSONDecoder().decode(SessionKey.self, from: JSONEncoder().encode(key)) == key)
        #expect(try JSONDecoder().decode(MachineRef.self, from: machine) == key.machineRef)
    }

    @Test func oldCacheKeysStillFindTheDefaultGroupOnly() throws {
        struct Draft: Codable {
            let key: SessionKey
            let text: String
        }
        let old = Data(#"[{"key":{"machineID":"mac","sessionID":"s1"},"text":"draft"}]"#.utf8)
        let saved = try JSON.decoder.decode([Draft].self, from: old)
        let draft = try #require(saved.first)
        #expect(try JSON.sortedEncoder.encode(saved) == old)
        var key = try #require(SessionKey(path: "mac/s1"))
        var cache = [draft.key: draft.text]
        #expect(cache[key] == "draft")
        key.group = "g1"
        #expect(cache[key] == nil)
        cache[key] = "other"
        #expect(Set(cache.keys.map(\.machineRef)).count == 2)
        key.group = ""
        #expect(key.hubGroup == nil && key.path == "mac/s1")
        #expect(cache[key] == "draft")
    }

    @Test func delimitersInsideTheSessionIDAreNotGroupPrefixes() {
        #expect(SessionKey(path: "mac/a|b") == SessionKey(machineID: "mac", sessionID: "a|b"))
        #expect(SessionKey(path: "g1|mac/a|b/c") == SessionKey(group: "g1", machineID: "mac", sessionID: "a|b/c"))
        #expect(MachineRef(path: "g1|a|b") == MachineRef(group: "g1", id: "a|b"))
        #expect(SessionKey(path: "mac/pane:12")?.isPane == true)
        #expect(SessionKey(path: "pane:12/s1")?.isPane == false)
    }

    @Test(arguments: ["", "mac", "/s1", "mac/", "g1|mac", "g1|/s1", "g1|mac/"])
    func incompleteSessionPathsFail(_ path: String) {
        #expect(SessionKey(path: path) == nil)
    }
}
