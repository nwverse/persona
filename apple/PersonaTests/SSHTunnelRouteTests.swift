import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The app's side of the SSH tunnel (docs/operations/network.md「Connecting to hub through SSH」): a routed hub keeps its own address and only
/// the URLs put on the wire change; pairings saved before keep decoding; picking the way asks the hub's own addresses
/// first. The tunnel itself is tested against a real sshd in apple/Packages/PersonaSSH.
@Suite(.serialized)
struct SSHTunnelRouteTests {
    let hub = URL(string: "https://hub.example.com/persona")!
    let tunnel = URL(string: "http://127.0.0.1:52001")!

    @Test func routedRequestsGoThroughTheTunnel() {
        // Only this suite's hub: other suites route their own hubs meanwhile (suites interleave).
        defer { HubTransport.route(hub, via: nil) }
        let api = APIClient(config: ServerConfig(url: hub, token: "t"))
        #expect(api.url("/api/v1/machines").absoluteString == "https://hub.example.com/persona/api/v1/machines")
        HubTransport.route(hub, via: tunnel)
        // The path under the hub's address and the query stay; scheme, host and port are the tunnel's.
        #expect(api.url("/api/v1/sessions", query: ["machine": "mac"]).absoluteString
                == "http://127.0.0.1:52001/persona/api/v1/sessions?machine=mac")
        // The probe that asks whether the hub answers at its own address never goes through the tunnel.
        #expect(api.url("/api/v1/health", direct: true).host() == "hub.example.com")
        // A WebSocket stays a WebSocket (plain, the tunnel is TCP).
        let ws = URL(string: "wss://hub.example.com/persona/api/v1/ws?features=sessions_delta")!
        #expect(HubTransport.resolve(ws, hub: hub).absoluteString == "ws://127.0.0.1:52001/persona/api/v1/ws?features=sessions_delta")
        // Another hub is left alone; a trailing slash is the same hub.
        let other = URL(string: "http://hub-b.example.com:18660")!
        #expect(HubTransport.resolve(other.appending(path: "x"), hub: other).host() == "hub-b.example.com")
        #expect(HubTransport.via(URL(string: "https://hub.example.com/persona/")!) == tunnel)
        HubTransport.route(hub, via: nil)
        #expect(api.url("/api/v1/machines").host() == "hub.example.com")
    }

    @Test func closingOneTunnelLeavesTheRouteAnotherOneSet() {
        // A hub with two ways through: the one taking over routes first, the one it replaces closes afterwards
        // (AppModel.only), and must not take the new route with it.
        let other = URL(string: "http://127.0.0.1:52002")!
        defer { HubTransport.route(hub, via: nil) }
        HubTransport.route(hub, via: tunnel)
        HubTransport.route(hub, via: other)
        HubTransport.unroute(hub, from: tunnel)
        #expect(HubTransport.via(hub) == other)
        HubTransport.unroute(hub, from: other)
        #expect(HubTransport.via(hub) == nil)
    }

    @Test func pairingsSavedBeforeKeepDecoding() throws {
        // A registry written before the tunnel: no ssh, the same hub.
        let old = #"{"hubs":[{"id":"h1","config":{"url":"http://hub-b.example.com:18660","token":"t"},"group":"","addedAt":0}],"groupNames":{}}"#
        let r = try JSONDecoder().decode(HubRegistry.self, from: Data(old.utf8))
        #expect(r.hubs.first?.ssh == nil)
        // A route round-trips; a sparse one fills in the defaults.
        var hub = r.hubs[0]
        hub.ssh = SSHRoute(host: "ssh.example.com", user: "me:hub", hostKey: "SHA256:abc", hostKeyAlgorithm: "ED25519", always: true)
        let back = try JSONDecoder().decode(PairedHub.self, from: JSONEncoder().encode(hub))
        #expect(back.ssh == hub.ssh)
        #expect(back.sshBackups == nil && back.sshEndpoints == [hub.ssh!])
        let sparse = try JSONDecoder().decode(SSHRoute.self, from: Data(#"{"host":"h","user":"u"}"#.utf8))
        #expect(sparse.port == 22 && sparse.targetHost == "127.0.0.1" && sparse.targetPort == 18660 && !sparse.always)
        // Not used before its server's key is confirmed.
        #expect(!sparse.isUsable)
        #expect(SSHRoute(host: "h", user: "u", hostKey: "SHA256:x").isUsable)
        #expect(SSHRoute(host: "h", port: 2222, user: "u").label == "u@h:2222")
    }

    @Test func orderKeepsEachServersOwnKeyAndTargetAndOneHubPolicy() throws {
        var paired = PairedHub(config: ServerConfig(url: hub, token: "test"))
        let a = SSHRoute(host: "a.example.test", user: "one", hostKey: "SHA256:first", hostKeyAlgorithm: "ED25519")
        let b = SSHRoute(host: "b.example.test", port: 2222, user: "two", targetHost: "hub.example.test",
                         targetPort: 8080, hostKey: "SHA256:second", hostKeyAlgorithm: "RSA", viaInAppTunnel: true)
        paired.setSSHEndpoints([a, b], always: true)
        let saved = try JSONEncoder().encode(paired)
        var restored = try JSONDecoder().decode(PairedHub.self, from: saved)
        #expect(restored.sshEndpoints.map(\.hostKey) == [a.hostKey, b.hostKey])
        #expect(restored.availableSSHEndpoints(hasCarrier: false).map(\.host) == [a.host])
        restored.setSSHEndpoints(Array(restored.sshEndpoints.reversed()), always: true)
        var first = b
        first.always = true
        #expect(restored.sshEndpoints == [first, a])
        #expect(restored.availableSSHEndpoints(hasCarrier: false) == [a])
        #expect(restored.availableSSHEndpoints(hasCarrier: true) == [first, a])
        restored.setSSHEndpoints([a], always: false)
        #expect(restored.sshBackups == nil && restored.sshEndpoints == [a])
        restored.setSSHEndpoints([], always: false)
        #expect(restored.ssh == nil && restored.sshEndpoints.isEmpty)
    }

    @Test func editingTheOrderKeepsPinsAndDoesNotMutateTheSavedList() {
        var paired = PairedHub(config: ServerConfig(url: hub, token: "test"))
        let a = SSHRoute(host: "a.example.test", user: "one", hostKey: "SHA256:first")
        let b = SSHRoute(host: "b.example.test", user: "two", hostKey: "SHA256:second")
        let c = SSHRoute(host: "c.example.test", user: "three", hostKey: "SHA256:third")
        #expect(paired.editingSSH(nil, replacement: a, position: 1) == [a])
        paired.setSSHEndpoints([a, b], always: false)
        #expect(paired.editingSSH(nil, replacement: c, position: 2) == [a, c, b])
        #expect(paired.editingSSH(b, replacement: b, position: 1) == [b, a])
        #expect(paired.editingSSH(a, replacement: a, position: 2) == [b, a])
        #expect(paired.editingSSH(a, replacement: c, position: 2) == [b, c])
        #expect(paired.editingSSH(a, replacement: nil, position: 1) == [b])
        #expect(paired.editingSSH(b, replacement: a, position: 2) == nil)
        #expect(paired.editingSSH(c, replacement: nil, position: 1) == nil)
        #expect(paired.editingSSH(nil, replacement: c, position: 0) == nil)
        #expect(paired.editingSSH(b, replacement: b, position: 3) == nil)
        #expect(paired.editingSSH(nil, replacement: SSHRoute(host: "x.example.test", user: "x"), position: 1) == nil)
        #expect(paired.sshEndpoints == [a, b])
    }

    @Test func duplicateAndUnconfirmedServersAreNotDialled() {
        var paired = PairedHub(config: ServerConfig(url: hub, token: "test"))
        let a = SSHRoute(host: "a.example.test", user: "one", hostKey: "SHA256:first")
        var duplicate = a
        duplicate.host = a.host.uppercased()
        duplicate.hostKey = "SHA256:other"
        var anotherPort = a
        anotherPort.port = 2222
        anotherPort.hostKey = "SHA256:second"
        paired.setSSHEndpoints([a, duplicate, SSHRoute(host: "b.example.test", user: "two"), anotherPort], always: false)
        #expect(paired.availableSSHEndpoints(hasCarrier: true) == [a, anotherPort])
    }

    @Test func throughTheInAppTunnelIsKeptWithTheRoute() throws {
        // Saved before the switch: off.
        #expect(try !JSONDecoder().decode(SSHRoute.self, from: Data(#"{"host":"h","user":"u"}"#.utf8)).viaInAppTunnel)
        let route = SSHRoute(host: " test-host.example.com", port: 2222, user: "u", hostKey: "SHA256:x", viaInAppTunnel: true)
        let back = try JSONDecoder().decode(SSHRoute.self, from: JSONEncoder().encode(route))
        #expect(back == route && back.viaInAppTunnel)
        // What the core forwards to is the real server (IPv6 in brackets); the key stays this server's.
        #expect(route.server == "test-host.example.com:2222")
        #expect(SSHRoute(host: "fd00::1", user: "u").server == "[fd00::1]:22")
        var other = route
        other.viaInAppTunnel = false
        #expect(route.sameServer(other))
    }

    @Test func aSingleAddressIsAskedBeforeTheTunnel() async {
        let c = HubRoute.Candidate(config: ServerConfig(url: hub, token: "t"))
        // `pick` takes a single place without asking; `answering` asks, and says when nobody answers.
        let asked = Counter()
        #expect(await HubRoute.pick([c], probe: { _ in await asked.add(); return false }) == c)
        #expect(await asked.n == 0)
        #expect(await HubRoute.answering([c], probe: { _ in await asked.add(); return false }) == nil)
        #expect(await asked.n == 1)
        #expect(await HubRoute.answering([c], probe: { _ in true }) == c)
        // Several, none answering: `pick` still hands the socket the first, `answering` nothing.
        let d = HubRoute.Candidate(config: ServerConfig(url: tunnel, token: "t"))
        #expect(await HubRoute.pick([c, d], probe: { _ in false }) == c)
        #expect(await HubRoute.answering([c, d], probe: { _ in false }) == nil)
        #expect(await HubRoute.answering([c, d], probe: { $0.url == self.tunnel }) == d)
    }

    @Test func connectionDetailsSayTheWay() {
        let now = Date.now
        let through = ConnectionDetails.facts(phase: .online, link: .connected, nextTry: nil, lastOnline: now, rtt: nil, outbox: 0,
                                              now: now, ssh: .init(server: "me@ssh.example.com", routed: true))
        #expect(through.first == "线路：经 SSH 隧道（me@ssh.example.com）")
        let down = ConnectionDetails.facts(phase: .connecting, link: .connecting, nextTry: nil, lastOnline: nil, rtt: nil, outbox: 0,
                                           now: now, ssh: .init(server: "me@ssh.example.com", routed: false, problem: "SSH 服务器的指纹变了，已拒绝连接"))
        #expect(down.prefix(2) == ["线路：直连", "SSH 隧道：SSH 服务器的指纹变了，已拒绝连接"])
        // No tunnel set up: the lines are what they were.
        #expect(ConnectionDetails.facts(phase: .online, link: .connected, nextTry: nil, lastOnline: now, rtt: nil, outbox: 0, now: now).isEmpty)
    }
}

private actor Counter {
    var n = 0
    func add() { n += 1 }
}
