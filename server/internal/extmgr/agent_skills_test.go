package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// agentSkillsNode is a fake node that answers agent.skills.apply as a real one does: it keeps the listed skills it has
// with the listed digest, keeps a skill sent with files only when they hash to its digest, drops every skill not
// listed, and answers the listed skills it lacks. It records the params of every call.
type agentSkillsNode struct {
	mu    sync.Mutex
	calls []nodeproto.AgentSkillsApply
	have  map[string]string            // name → digest
	files map[string]map[string][]byte // name → files kept
	// fail, when set, is the error every call answers (a node from before the method, a full disk).
	fail error
}

func (n *agentSkillsNode) apply(params nodeproto.AgentSkillsApply) (nodeproto.AgentSkillsApplied, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, params)
	if n.fail != nil {
		return nodeproto.AgentSkillsApplied{}, n.fail
	}
	if params.Skills == nil {
		return nodeproto.AgentSkillsApplied{}, nil
	}
	have, files := map[string]string{}, map[string]map[string][]byte{}
	need := []string{}
	for _, s := range params.Skills {
		switch {
		case s.Files != nil && assistantskills.ProgramSkillDigest(s.Files) == s.Digest:
			have[s.Name], files[s.Name] = s.Digest, s.Files
		case s.Files == nil && n.have[s.Name] == s.Digest:
			have[s.Name], files[s.Name] = s.Digest, n.files[s.Name]
		default:
			need = append(need, s.Name)
		}
	}
	n.have, n.files = have, files
	return nodeproto.AgentSkillsApplied{Need: need}, nil
}

// failWith makes every later call answer err.
func (n *agentSkillsNode) failWith(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.fail = err
}

// sent is a copy of the calls so far.
func (n *agentSkillsNode) sent() []nodeproto.AgentSkillsApply {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.calls)
}

// kept is what the node keeps now, name → digest.
func (n *agentSkillsNode) kept() map[string]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[string]string{}
	for k, v := range n.have {
		out[k] = v
	}
	return out
}

// keptFiles are the files the node keeps of skill name.
func (n *agentSkillsNode) keptFiles(name string) map[string][]byte {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.files[name]
}

// waitCalls waits for the node to have had want calls in all, and fails on more or fewer.
func (n *agentSkillsNode) waitCalls(t *testing.T, want int) []nodeproto.AgentSkillsApply {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(n.sent()) < want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	got := n.sent()
	if len(got) != want {
		t.Fatalf("agent.skills.apply %d times, want %d: %+v", len(got), want, got)
	}
	return got
}

// connectAgentSkillsNode adds machine id of goos / goarch, online through a fake node (agentSkillsNode). capable: its
// handshake announces agent_skills_v1 under the current node protocol; otherwise it says neither.
func connectAgentSkillsNode(t *testing.T, h *Manager, id, goos, goarch string, capable bool) (*Machine, *agentSkillsNode) {
	t.Helper()
	info := proto.NodeInfo{OS: goos, Arch: goarch}
	if capable {
		info.Protocol, info.Capabilities = nodeproto.Version, []string{nodeproto.AgentSkills}
	}
	return connectAgentSkillsNodeWith(t, h, id, info)
}

func connectAgentSkillsNodeWith(t *testing.T, h *Manager, id string, info proto.NodeInfo) (*Machine, *agentSkillsNode) {
	t.Helper()
	n := &agentSkillsNode{}
	m := newMachine(h, MachineConfig{ID: id, Name: id})
	m.info = info
	hubIn, nodeOut := io.Pipe()
	nodeIn, hubOut := io.Pipe()
	hubPeer, nodePeer := rpc.New("h", hubOut), rpc.New("n", nodeOut)
	nodePeer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method != nodeproto.MethodAgentSkillsApply {
			return map[string]any{}, nil
		}
		var params nodeproto.AgentSkillsApply
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		return n.apply(params)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = hubOut.Close(); _ = nodeOut.Close() })
	go func() { _ = hubPeer.Serve(ctx, hubIn) }()
	go func() { _ = nodePeer.Serve(ctx, nodeIn) }()
	m.peer, m.online = hubPeer, true
	h.fleetMu.Lock()
	if h.byID == nil {
		h.byID = map[string]*Machine{}
	}
	h.byID[id] = m
	h.machines = append(h.machines, m)
	h.fleetMu.Unlock()
	return m, n
}

// agentSkillsLog is every line the manager logged.
type agentSkillsLog struct {
	mu    sync.Mutex
	lines []string
}

// about are the lines logged about the skills for Agents.
func (l *agentSkillsLog) about() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range l.lines {
		if strings.Contains(s, "skills for Agents") {
			out = append(out, s)
		}
	}
	return out
}

// agentSkillsHub is a manager with the extensions started on a market-capable store, whose log lines are kept.
func agentSkillsHub(t *testing.T) (*Manager, *agentSkillsLog) {
	t.Helper()
	h := newTestManager(t)
	l := &agentSkillsLog{}
	prev := h.opts.Logf
	h.opts.Logf = func(format string, args ...any) {
		l.mu.Lock()
		l.lines = append(l.lines, fmt.Sprintf(format, args...))
		l.mu.Unlock()
		prev(format, args...)
	}
	h.store = &marketTestStore{extensionStore: newExtensionStore()}
	startTestExtensions(t, h)
	return h, l
}

// agentSkillsPackage writes package id whose skill "helper" is marked agents and whose skill "notes" is not.
func agentSkillsPackage(t *testing.T, id string) string {
	return agentSkillsPackageNamed(t, id, "helper")
}

// agentSkillsPackageNamed is agentSkillsPackage with the skill marked agents named skill; the other is "notes" beside
// "helper", "<skill>-notes" otherwise (one id is one extension's).
func agentSkillsPackageNamed(t *testing.T, id, skill string) string {
	t.Helper()
	notes := "notes"
	if skill != "helper" {
		notes = skill + "-notes"
	}
	dir := declarativePackage(t, fmt.Sprintf(`{"manifest_version": 1, "id": %q, "name": "Helper", "version": "1.0.0",
		"contributes": {"skills": [{"id": %q, "dir": "skills/%s", "agents": true},
			{"id": %q, "dir": "skills/%s"}]}}`, id, skill, skill, notes, notes))
	writePackageFile(t, dir, "skills/"+skill+"/SKILL.md", "# "+skill+"\nUse it.\n")
	writePackageFile(t, dir, "skills/"+skill+"/scripts/run.sh", "#!/bin/sh\necho "+skill+"\n")
	writePackageFile(t, dir, "skills/"+notes+"/SKILL.md", "# "+notes+"\n")
	return dir
}

// installOfficial installs package id at dir from the official market (a signed index on a fake GitHub, the
// catalog's preview, the install from a phone), answering the market's id.
func installOfficial(t *testing.T, h *Manager, phone, dir, id string) string {
	t.Helper()
	mux := h.routes()
	pkg := tarDir(t, dir)
	key := newMarketKey(t)
	useOfficialMarket(t, "github:example/plugins", key.text)
	ix, _ := json.Marshal(map[string]any{"market_version": 1, "name": "Official", "signing_key": key.text,
		"extensions": []any{marketEntry(t, dir, "release:v1/"+id+".tar.gz", pkg)}})
	gh := &fakeGitHub{release: "v1", files: map[string][]byte{extension.IndexFile: key.sign(ix)}, assets: map[string][]byte{id + ".tar.gz": pkg}}
	srv := httptest.NewTLSServer(gh)
	t.Cleanup(srv.Close)
	gh.storage = srv.URL
	h.extensions.markets.client, h.extensions.markets.githubAPI = srv.Client(), srv.URL
	markets := marketList(t, h, phone)
	if len(markets) != 1 || markets[0]["official"] != true {
		t.Fatalf("markets: %+v", markets)
	}
	mid := markets[0]["id"].(string)
	waitMarketsRead(t, h)
	code, pv := call(t, mux, "POST", "/api/v1/plugins/-/catalog/preview", phone, fmt.Sprintf(`{"market": %q, "plugin": %q}`, mid, id))
	if code != 200 || pv["preview_id"] == nil {
		t.Fatalf("preview: %d %v", code, pv)
	}
	if code, out := call(t, mux, "POST", "/api/v1/plugins/-/install", phone, fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); code != 200 {
		t.Fatalf("install: %d %v", code, out)
	}
	if p := h.extensions.reg.Get(id); p == nil || !officialPackage(p.Record, h.marketSpec) {
		t.Fatalf("installed as the official market's package: %+v", p)
	}
	return mid
}

func writePackageFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	at := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// names are the skills one call lists.
func agentSkillNames(c nodeproto.AgentSkillsApply) []string {
	var out []string
	for _, s := range c.Skills {
		out = append(out, s.Name)
	}
	return out
}

// withFiles are the skills one call carries files for.
func agentSkillsWithFiles(c nodeproto.AgentSkillsApply) []string {
	var out []string
	for _, s := range c.Skills {
		if s.Files != nil {
			out = append(out, s.Name)
		}
	}
	return out
}

// Who may give the Agents a skill: a package installed from the official market (verified with the current or a
// retired official key, under any spelling of its spec) or one under `extension dev`; never a private market's, a
// local upload or directory, a built-in, a remote plugin without a package, a record whose origin names another id,
// or one whose market the manager no longer has.
func TestAgentSkillsAllowedPredicate(t *testing.T) {
	official, retired, private := newMarketKey(t).text, newMarketKey(t).text, newMarketKey(t).text
	was := extension.Official
	extension.Official = extension.OfficialMarket{Spec: "github:example/plugins", SigningKey: official, PreviousSigningKeys: []string{retired}}
	t.Cleanup(func() { extension.Official = was })
	specs := map[string]string{
		"off1": "github:example/plugins",
		"off2": "https://github.com/example/plugins",
		"priv": "github:someone/plugins",
	}
	specOf := func(id string) (string, bool) { s, ok := specs[id]; return s, ok }
	good := extension.Record{ID: "helper", Source: extension.SourceInstalled, Origin: extension.MarketOrigin("off1", "helper"),
		MarketKey: official, Enabled: true}
	with := func(edit func(*extension.Record)) extension.Record {
		r := good
		edit(&r)
		return r
	}
	for _, tc := range []struct {
		name    string
		rec     extension.Record
		allowed bool
	}{
		{"official, current key", good, true},
		{"official, retired key", with(func(r *extension.Record) { r.MarketKey = retired }), true},
		{"official market under another spec", with(func(r *extension.Record) { r.Origin = extension.MarketOrigin("off2", "helper") }), true},
		{"official package, program attached", with(func(r *extension.Record) {
			r.Remote = &extension.Remote{RPCSocket: "/run/helper.sock", Package: true}
		}), true},
		{"extension dev", extension.Record{ID: "helper", Source: extension.SourceDev, Enabled: true}, true},
		{"private market", with(func(r *extension.Record) { r.Origin, r.MarketKey = extension.MarketOrigin("priv", "helper"), private }), false},
		{"private market, official key", with(func(r *extension.Record) { r.Origin = extension.MarketOrigin("priv", "helper") }), false},
		{"official market, private key", with(func(r *extension.Record) { r.MarketKey = private }), false},
		{"official market, no key", with(func(r *extension.Record) { r.MarketKey = "" }), false},
		{"local upload", with(func(r *extension.Record) { r.Origin, r.MarketKey = "", "" }), false},
		{"local directory", with(func(r *extension.Record) { r.Origin, r.MarketKey = "dir:/tmp/helper", "" }), false},
		{"built-in", with(func(r *extension.Record) {
			r.Source, r.Origin, r.MarketKey = extension.SourceBuiltin, "builtin:helper", ""
		}), false},
		{"remote plugin", with(func(r *extension.Record) { r.Remote = &extension.Remote{} }), false},
		{"origin of another id", with(func(r *extension.Record) { r.Origin = extension.MarketOrigin("off1", "other") }), false},
		{"market the manager no longer has", with(func(r *extension.Record) { r.Origin = extension.MarketOrigin("gone", "helper") }), false},
	} {
		p := &extension.Extension{Record: tc.rec}
		if got := agentSkillsAllowed(p, specOf); got != tc.allowed {
			t.Errorf("%s: allowed = %v, want %v", tc.name, got, tc.allowed)
		}
		if tc.rec.Source != extension.SourceDev {
			if got := officialPackage(tc.rec, specOf); got != tc.allowed {
				t.Errorf("%s: officialPackage = %v, want %v", tc.name, got, tc.allowed)
			}
		}
	}
}

// A package under `extension dev` hands the computer its skill marked agents and only that one: first the digests
// alone, then one call with that skill's files, which the node keeps. Nothing changed: no call; a new connection:
// one call with the digests alone, and no files since the node has them.
func TestAgentSkillsDevPackageRound(t *testing.T) {
	h, _ := agentSkillsHub(t)
	ctx := context.Background()
	if _, err := h.extensions.reg.AddDev(agentSkillsPackage(t, "helper-dev"), nil, nil); err != nil {
		t.Fatal(err)
	}
	m, node := connectAgentSkillsNode(t, h, "m1", "linux", "amd64", true)

	h.syncAgentSkills(ctx, m, true)
	calls := node.waitCalls(t, 2)
	first := calls[0]
	if !slices.Equal(agentSkillNames(first), []string{"helper"}) || agentSkillsWithFiles(first) != nil {
		t.Fatalf("the digests first, of the skill marked agents only: %+v", first)
	}
	s := first.Skills[0]
	if s.Extension != "helper-dev" || !strings.HasPrefix(s.Digest, "p2-") {
		t.Fatalf("named with its extension and a program digest: %+v", s)
	}
	second := calls[1]
	if !slices.Equal(agentSkillNames(second), []string{"helper"}) || !slices.Equal(agentSkillsWithFiles(second), []string{"helper"}) {
		t.Fatalf("then the whole list with that skill's files: %+v", second)
	}
	if got := node.kept(); len(got) != 1 || got["helper"] != s.Digest {
		t.Fatalf("the node keeps it: %v", got)
	}
	if f := node.keptFiles("helper"); string(f["SKILL.md"]) != "# helper\nUse it.\n" || string(f["scripts/run.sh"]) == "" || len(f) != 2 {
		t.Fatalf("its files: %v", keys(f))
	}

	h.syncAgentSkills(ctx, m, false)
	node.waitCalls(t, 2) // the same set: not called

	h.syncAgentSkills(ctx, m, true)
	calls = node.waitCalls(t, 3)
	if agentSkillsWithFiles(calls[2]) != nil || !slices.Equal(agentSkillNames(calls[2]), []string{"helper"}) {
		t.Fatalf("connected again: the digests alone, no files the node has: %+v", calls[2])
	}
}

// Every registry change reaches the computers through the change hook: the extension switched off empties their list
// (an empty list, not nil: the node drops the skill), switched on sends it again; a package under `extension dev`
// joins the list when it starts and leaves it when it ends; uninstalled, the official package's skill goes too.
func TestAgentSkillsFollowRegistryChanges(t *testing.T) {
	h, phone, _ := marketHub(t)
	ctx := context.Background()
	mux := h.routes()
	installOfficial(t, h, phone, agentSkillsPackage(t, "helper-market"), "helper-market")
	m, node := connectAgentSkillsNode(t, h, "m1", "linux", "amd64", true)
	h.syncAgentSkills(ctx, m, true)
	node.waitCalls(t, 2)

	if code, out := call(t, mux, "PUT", "/api/v1/extensions/helper-market/-/enabled", phone, `{"enabled": false}`); code != 200 {
		t.Fatalf("switch off: %d %v", code, out)
	}
	calls := node.waitCalls(t, 3)
	if calls[2].Skills == nil || len(calls[2].Skills) != 0 || len(node.kept()) != 0 {
		t.Fatalf("switched off: the node is told to drop it: %+v, keeps %v", calls[2], node.kept())
	}

	if code, out := call(t, mux, "PUT", "/api/v1/extensions/helper-market/-/enabled", phone, `{"enabled": true}`); code != 200 {
		t.Fatalf("switch on: %d %v", code, out)
	}
	calls = node.waitCalls(t, 5)
	if agentSkillsWithFiles(calls[3]) != nil || !slices.Equal(agentSkillsWithFiles(calls[4]), []string{"helper"}) {
		t.Fatalf("switched on: the digest, then its files: %+v", calls[3:])
	}
	if got := node.kept(); len(got) != 1 || got["helper"] == "" {
		t.Fatalf("the node has it again: %v", got)
	}

	if _, err := h.extensions.reg.AddDev(agentSkillsPackageNamed(t, "writing", "drafts"), nil, nil); err != nil {
		t.Fatal(err)
	}
	calls = node.waitCalls(t, 7)
	if names := agentSkillNames(calls[5]); len(names) != 2 || !slices.Contains(names, "drafts") || !slices.Contains(names, "helper") ||
		!slices.Equal(agentSkillsWithFiles(calls[6]), []string{"drafts"}) {
		t.Fatalf("extension dev started: its skill joins the list, its files alone sent: %+v", calls[5:])
	}
	if got := node.kept(); len(got) != 2 || got["drafts"] == "" {
		t.Fatalf("the node has both: %v", got)
	}
	if err := h.extensions.reg.RemoveDev("writing"); err != nil {
		t.Fatal(err)
	}
	calls = node.waitCalls(t, 8)
	if !slices.Equal(agentSkillNames(calls[7]), []string{"helper"}) || agentSkillsWithFiles(calls[7]) != nil {
		t.Fatalf("extension dev ended: its skill leaves, nothing resent: %+v", calls[7])
	}

	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/helper-market/-/", phone, ""); code != 200 {
		t.Fatalf("uninstall: %d %v", code, out)
	}
	calls = node.waitCalls(t, 9)
	if calls[8].Skills == nil || len(calls[8].Skills) != 0 || len(node.kept()) != 0 {
		t.Fatalf("uninstalled: the node drops it: %+v", calls[8])
	}
}

// A package installed from a directory (not the official market) does not give the Agents its skill marked agents:
// the computer is told of none, while the assistant still gets the skill as before.
func TestAgentSkillsLocalPackageStaysWithTheAssistant(t *testing.T) {
	h, _ := agentSkillsHub(t)
	ctx := context.Background()
	installForTest(t, h, agentSkillsPackage(t, "helper-local"))
	m, node := connectAgentSkillsNode(t, h, "m1", "linux", "amd64", true)

	h.syncAgentSkills(ctx, m, true)
	calls := node.waitCalls(t, 1)
	if calls[0].Skills == nil || len(calls[0].Skills) != 0 || len(node.kept()) != 0 {
		t.Fatalf("the computer's Agents get none: %+v", calls[0])
	}
	if got := assistantSkills(t, h, "m1"); got["helper"].Name == "" || got["notes"].Name == "" {
		t.Fatalf("the assistant gets both skills as before: %v", got)
	}
}

// A package installed from the official market (signed index, catalog preview, install) gives the computers' Agents
// its skill marked agents; once that market is removed, its packages are no longer the official market's and the
// computers drop the skill.
func TestAgentSkillsOfficialMarketPackage(t *testing.T) {
	h, phone, _ := marketHub(t)
	ctx := context.Background()
	mux := h.routes()
	mid := installOfficial(t, h, phone, agentSkillsPackage(t, "helper-market"), "helper-market")

	m, node := connectAgentSkillsNode(t, h, "m1", "linux", "amd64", true)
	h.syncAgentSkills(ctx, m, true)
	calls := node.waitCalls(t, 2)
	if !slices.Equal(agentSkillNames(calls[0]), []string{"helper"}) || calls[0].Skills[0].Extension != "helper-market" {
		t.Fatalf("its skill marked agents reaches the computer: %+v", calls[0])
	}
	if got := node.kept(); len(got) != 1 || got["helper"] == "" {
		t.Fatalf("the node keeps it: %v", got)
	}

	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/-/markets/"+mid, phone, ""); code != 200 {
		t.Fatalf("remove the market: %d %v", code, out)
	}
	calls = node.waitCalls(t, 3)
	if calls[2].Skills == nil || len(calls[2].Skills) != 0 || len(node.kept()) != 0 {
		t.Fatalf("the market gone: the computer drops the skill: %+v", calls[2])
	}
	waitMarketsRead(t, h)
}

// A node that does not announce agent_skills_v1, or announces it without the handshake's protocol, is never called. A
// node that answers the method is unknown (one from before it) costs no log line; any other failure is logged.
func TestAgentSkillsNodesThatCannotOrFail(t *testing.T) {
	h, logs := agentSkillsHub(t)
	ctx := context.Background()
	if _, err := h.extensions.reg.AddDev(agentSkillsPackage(t, "helper-dev"), nil, nil); err != nil {
		t.Fatal(err)
	}
	old, oldNode := connectAgentSkillsNode(t, h, "old", "linux", "amd64", false)
	noProto, noProtoNode := connectAgentSkillsNodeWith(t, h, "noproto", proto.NodeInfo{OS: "linux", Arch: "amd64", Capabilities: []string{nodeproto.AgentSkills}})
	h.syncAgentSkills(ctx, old, true)
	h.syncAgentSkills(ctx, noProto, true)
	if n := len(oldNode.sent()) + len(noProtoNode.sent()); n != 0 {
		t.Fatalf("a node that cannot was called %d times", n)
	}

	before, beforeNode := connectAgentSkillsNode(t, h, "before", "linux", "amd64", true)
	beforeNode.failWith(errors.New("unknown method " + nodeproto.MethodAgentSkillsApply))
	h.syncAgentSkills(ctx, before, true)
	beforeNode.waitCalls(t, 1)
	if got := logs.about(); len(got) != 0 {
		t.Fatalf("an unknown method is not logged: %v", got)
	}

	full, fullNode := connectAgentSkillsNode(t, h, "full", "linux", "amd64", true)
	fullNode.failWith(errors.New("no space left on device"))
	h.syncAgentSkills(ctx, full, true)
	fullNode.waitCalls(t, 1)
	if got := logs.about(); len(got) != 1 || !strings.Contains(got[0], "[full]") || !strings.Contains(got[0], "no space left") {
		t.Fatalf("another failure is logged once: %v", got)
	}
}

// A skill marked agents with programs goes to each computer with its own platform's build at bin/<name>; a computer
// of a platform without a build does not get that skill, and gets the others.
func TestAgentSkillsProgramsPerPlatform(t *testing.T) {
	h, _ := agentSkillsHub(t)
	ctx := context.Background()
	dir := declarativePackage(t, `{"manifest_version": 1, "id": "docs-dev", "name": "Docs", "version": "1.0.0", "contributes": {
		"skills": [{"id": "docs", "dir": "skills/docs", "agents": true, "programs": {"docs": {
			"linux-amd64": "bin/docs-linux-amd64", "darwin-arm64": "bin/docs-darwin-arm64"}}},
			{"id": "plain", "dir": "skills/plain", "agents": true}]}}`)
	writePackageFile(t, dir, "skills/docs/SKILL.md", "# docs\nRun bin/docs.\n")
	writePackageFile(t, dir, "skills/plain/SKILL.md", "# plain\n")
	writePackageFile(t, dir, "bin/docs-linux-amd64", "ELF linux")
	writePackageFile(t, dir, "bin/docs-darwin-arm64", "Mach-O darwin")
	if _, err := h.extensions.reg.AddDev(dir, nil, nil); err != nil {
		t.Fatal(err)
	}
	lin, linNode := connectAgentSkillsNode(t, h, "lin", "linux", "amd64", true)
	pi, piNode := connectAgentSkillsNode(t, h, "pi", "linux", "arm64", true)

	h.syncAgentSkills(ctx, lin, true)
	calls := linNode.waitCalls(t, 3)
	if !slices.Equal(agentSkillNames(calls[0]), []string{"docs", "plain"}) || !slices.Equal(calls[0].Skills[0].Programs, []string{"docs"}) {
		t.Fatalf("both skills, docs naming its program: %+v", calls[0])
	}
	files := linNode.keptFiles("docs")
	if string(files["bin/docs"]) != "ELF linux" || string(files["SKILL.md"]) != "# docs\nRun bin/docs.\n" || len(files) != 2 {
		t.Fatalf("only linux-amd64's build, at bin/docs: %v", keys(files))
	}
	if got := linNode.kept(); len(got) != 2 {
		t.Fatalf("linux-amd64 keeps both: %v", got)
	}

	h.syncAgentSkills(ctx, pi, true)
	calls = piNode.waitCalls(t, 2)
	if !slices.Equal(agentSkillNames(calls[0]), []string{"plain"}) {
		t.Fatalf("no build for linux-arm64: docs stays away, plain goes: %+v", calls[0])
	}
	if got := piNode.kept(); len(got) != 1 || got["plain"] == "" {
		t.Fatalf("linux-arm64 keeps plain only: %v", got)
	}
}

// With the extensions not all read at start (held), no computer is called: they would drop the skills of those not read.
func TestAgentSkillsHeldSendsNothing(t *testing.T) {
	h, _ := agentSkillsHub(t)
	if _, err := h.extensions.reg.AddDev(agentSkillsPackage(t, "helper-dev"), nil, nil); err != nil {
		t.Fatal(err)
	}
	m, node := connectAgentSkillsNode(t, h, "m1", "linux", "amd64", true)
	h.extensions.agentSkillsState.hold()
	h.syncAgentSkills(context.Background(), m, true)
	h.syncAgentSkillsEverywhere(context.Background())
	time.Sleep(50 * time.Millisecond)
	if got := node.sent(); len(got) != 0 {
		t.Fatalf("held, yet called: %+v", got)
	}
}

// The skill's contribution switched off takes it out of the computers' list; switched on, it comes back.
func TestAgentSkillsContributionSwitch(t *testing.T) {
	h, phone, _ := marketHub(t)
	ctx := context.Background()
	mux := h.routes()
	installOfficial(t, h, phone, agentSkillsPackage(t, "helper-market"), "helper-market")
	m, node := connectAgentSkillsNode(t, h, "m1", "linux", "amd64", true)
	h.syncAgentSkills(ctx, m, true)
	node.waitCalls(t, 2)

	if code, out := call(t, mux, "PUT", "/api/v1/extensions/helper-market/-/contributions/skills/helper", phone, `{"enabled": false}`); code != 200 {
		t.Fatalf("switch the skill off: %d %v", code, out)
	}
	calls := node.waitCalls(t, 3)
	if calls[2].Skills == nil || len(calls[2].Skills) != 0 || len(node.kept()) != 0 {
		t.Fatalf("the switched-off skill leaves the computer: %+v", calls[2])
	}

	if code, out := call(t, mux, "PUT", "/api/v1/extensions/helper-market/-/contributions/skills/helper", phone, `{"enabled": true}`); code != 200 {
		t.Fatalf("switch the skill on: %d %v", code, out)
	}
	node.waitCalls(t, 5)
	if got := node.kept(); len(got) != 1 || got["helper"] == "" {
		t.Fatalf("back on the computer: %v", got)
	}
}
