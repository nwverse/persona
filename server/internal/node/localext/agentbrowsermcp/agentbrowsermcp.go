// Package agentbrowsermcp owns the scoped runtime MCP tickets and the default-off owner opt-in
// gate for read-only cross-machine browser tools of standalone coding Agents (RFC #51834 Stage 2).
// It also keeps the shared launch-key HMAC primitives used by the existing A2A MCP ticket.
//
//persona:layer application
package agentbrowsermcp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// NodeMethod is the node to Hub request method for verified read-only agent browser calls.
	NodeMethod = "agent.browser.call"

	a2aDomain       = "persona-runtime-a2a-v1"
	browserDomain   = "persona-runtime-browser-v1"
	browserScope    = "browser"
	launchKeyLen    = 64
	policyFileName  = "agent-browser-policy.json"
	maxPolicyBytes  = 16 << 10
	TicketTTL       = 15 * time.Minute
	maxTicketTTL    = 30 * time.Minute
	clockSkewSecond = 30
)

// State is the owner-controlled gate state. Zero is disabled with no allowed sites.
type State struct {
	enabled       bool
	revocationGen uint64
	allowedSites  []string
}

// Enabled reports whether the owner opted in.
func (s State) Enabled() bool { return s.enabled }

// RevocationGen returns the current kill-switch generation.
func (s State) RevocationGen() uint64 { return s.revocationGen }

// AllowedSites returns a copy of the canonical HTTPS allowlist.
func (s State) AllowedSites() []string { return slices.Clone(s.allowedSites) }

type policyFile struct {
	Enabled       bool     `json:"enabled"`
	RevocationGen uint64   `json:"revocation_gen"`
	AllowedSites  []string `json:"allowed_sites,omitempty"`
}

// Revocation reasons accepted by the active task-space cleanup hook.
const (
	RevokeReasonKillSwitch      = "kill_switch"
	RevokeReasonGateOff         = "gate_off"
	RevokeReasonPolicyDowngrade = "policy_downgrade"
	RevokeReasonSessionClosed   = "session_closed"
	RevokeReasonMachineDisabled = "machine_disabled"
)

// revocation notifies the Hub to actively close tracked agent-<hash>-<slot> task spaces.
type revocation struct {
	reason     string
	sessionID  string
	runtimeID  string
	machine    string
	taskSpaces []string
}

type activeSpace struct {
	sessionID string
	runtimeID string
	machine   string
	taskSpace string
}

// Gate is the owner-controlled opt-in toggle and kill switch for one node data directory.
type Gate struct {
	mu         sync.Mutex
	dir        string
	loaded     bool
	state      State
	err        error
	now        func() time.Time
	active     map[string]activeSpace
	revoker    func(ctx context.Context, reason, sessionID, runtimeID, machine string, taskSpaces []string) error
	lastReason string
}

var gates sync.Map // cleaned data dir -> *Gate

// GateFor returns the process-local gate for dir, loading its owner policy file lazily.
func GateFor(dir string) *Gate {
	key := filepath.Clean(dir)
	if g, ok := gates.Load(key); ok {
		return g.(*Gate)
	}
	g := &Gate{dir: key}
	actual, _ := gates.LoadOrStore(key, g)
	return actual.(*Gate)
}

func (g *Gate) clock() time.Time {
	if g.now != nil {
		return g.now().UTC()
	}
	return time.Now().UTC()
}

// TaskSpaceName is the isolated browser task-space name for one standalone Agent session slot.
func TaskSpaceName(sessionID, slot string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return "agent-" + hex.EncodeToString(sum[:12]) + "-" + slot
}

// SetRevoker registers the active task-space cleanup callback used on revocation events.
func (g *Gate) SetRevoker(fn func(ctx context.Context, reason, sessionID, runtimeID, machine string, taskSpaces []string) error) {
	g.mu.Lock()
	g.revoker = fn
	g.mu.Unlock()
}

func (g *Gate) snapshotActiveLocked(match func(activeSpace) bool) ([]string, []activeSpace) {
	var spaces []activeSpace
	for key, sp := range g.active {
		if match(sp) {
			spaces = append(spaces, sp)
			delete(g.active, key)
		}
	}
	slices.SortFunc(spaces, func(a, b activeSpace) int {
		if a.machine != b.machine {
			return strings.Compare(a.machine, b.machine)
		}
		return strings.Compare(a.taskSpace, b.taskSpace)
	})
	names := make([]string, 0, len(spaces))
	for _, sp := range spaces {
		names = append(names, sp.taskSpace)
	}
	return names, spaces
}

func (g *Gate) notifyRevocation(revoker func(ctx context.Context, reason, sessionID, runtimeID, machine string, taskSpaces []string) error, ev revocation) error {
	if revoker == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return revoker(ctx, ev.reason, ev.sessionID, ev.runtimeID, ev.machine, ev.taskSpaces)
}

func (g *Gate) trackActive(sessionID, runtimeID, machine, slot string, expectGen uint64) bool {
	if sessionID == "" || machine == "" {
		return false
	}
	if slot == "" {
		slot = "main"
	}
	if !validSlot(slot) {
		return false
	}
	taskSpace := TaskSpaceName(sessionID, slot)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.loadLocked(); err != nil || !g.state.enabled || g.state.revocationGen != expectGen {
		return false
	}
	if g.active == nil {
		g.active = map[string]activeSpace{}
	}
	g.active[machine+"\x00"+taskSpace] = activeSpace{sessionID: sessionID, runtimeID: runtimeID, machine: machine, taskSpace: taskSpace}
	return true
}

func (g *Gate) liveGen(expectGen uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.loadLocked(); err != nil {
		return false
	}
	return g.state.enabled && g.state.revocationGen == expectGen
}

// reclaimFencedCall re-checks the revocation generation after an in-flight Hub call returns. If
// a revocation advanced the generation or disabled the gate meanwhile, it removes the local
// active entry and actively asks the Hub to close the task space again.
func (g *Gate) reclaimFencedCall(ctx context.Context, sessionID, runtimeID, machine, slot string, expectGen uint64, tracked bool) error {
	if slot == "" {
		slot = "main"
	}
	g.mu.Lock()
	if err := g.loadLocked(); err != nil {
		g.mu.Unlock()
		return err
	}
	if g.state.enabled && g.state.revocationGen == expectGen {
		g.mu.Unlock()
		return nil
	}
	taskSpace := TaskSpaceName(sessionID, slot)
	if tracked {
		delete(g.active, machine+"\x00"+taskSpace)
	}
	reason := g.lastReason
	if reason == "" {
		reason = RevokeReasonSessionClosed
	}
	revoker := g.revoker
	g.mu.Unlock()
	if !tracked {
		return errors.New("agent browser request was revoked")
	}
	if err := g.notifyRevocation(revoker, revocation{
		reason: reason, sessionID: sessionID, runtimeID: runtimeID, machine: machine, taskSpaces: []string{taskSpace},
	}); err != nil {
		return err
	}
	return errors.New("agent browser request was revoked")
}

func (g *Gate) hasActiveSession(sessionID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, sp := range g.active {
		if sp.sessionID == sessionID {
			return true
		}
	}
	return false
}

func (g *Gate) revokeMatching(ctx context.Context, reason string, match func(activeSpace) bool, sessionID, machine string) error {
	g.mu.Lock()
	if err := g.loadLocked(); err != nil {
		g.mu.Unlock()
		return err
	}
	g.state.revocationGen++
	g.lastReason = reason
	g.err = nil
	taskSpaces, spaces := g.snapshotActiveLocked(match)
	persistErr := g.persistLocked()
	revoker := g.revoker
	var runtimeID string
	if len(spaces) > 0 {
		runtimeID = spaces[0].runtimeID
	}
	g.mu.Unlock()
	ev := revocation{reason: reason, sessionID: sessionID, runtimeID: runtimeID, machine: machine, taskSpaces: taskSpaces}
	revokeErr := g.notifyRevocation(revoker, ev)
	if persistErr != nil {
		return persistErr
	}
	return revokeErr
}

// RevokeSession bumps revocation_gen and actively closes one session's tracked task spaces.
func (g *Gate) RevokeSession(ctx context.Context, sessionID, reason string) error {
	if reason == "" {
		reason = RevokeReasonSessionClosed
	}
	return g.revokeMatching(ctx, reason, func(sp activeSpace) bool { return sp.sessionID == sessionID }, sessionID, "")
}

// RevokeMachine bumps revocation_gen and actively closes tracked task spaces on one machine.
func (g *Gate) RevokeMachine(ctx context.Context, machineID, reason string) error {
	if reason == "" {
		reason = RevokeReasonMachineDisabled
	}
	return g.revokeMatching(ctx, reason, func(sp activeSpace) bool { return sp.machine == machineID || strings.EqualFold(sp.machine, machineID) }, "", machineID)
}

func (g *Gate) policyPath() string { return filepath.Join(g.dir, policyFileName) }

func normalizeSites(sites []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(sites))
	for _, raw := range sites {
		origin, err := browsersite.ParseOrigin(raw)
		if err != nil {
			return nil, fmt.Errorf("agent browser policy: invalid allowed site: %w", err)
		}
		if !seen[origin] {
			seen[origin] = true
			out = append(out, origin)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (g *Gate) loadLocked() error {
	if g.loaded {
		return g.err
	}
	g.loaded = true
	if g.dir == "" || g.dir == "." {
		return nil
	}
	f, err := os.Open(g.policyPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		g.err = err
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxPolicyBytes {
		g.err = errors.New("agent browser policy is not a regular policy file within size limits")
		return g.err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPolicyBytes+1))
	if err != nil || len(data) > maxPolicyBytes {
		g.err = errors.New("agent browser policy is unreadable")
		return g.err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cfg policyFile
	if err := dec.Decode(&cfg); err != nil {
		g.err = fmt.Errorf("agent browser policy: %w", err)
		return g.err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		g.err = errors.New("agent browser policy has trailing data")
		return g.err
	}
	sites, err := normalizeSites(cfg.AllowedSites)
	if err != nil {
		g.err = err
		return err
	}
	g.state = State{enabled: cfg.Enabled, revocationGen: cfg.RevocationGen, allowedSites: sites}
	return nil
}

func (g *Gate) persistLocked() error {
	if g.dir == "" || g.dir == "." {
		return nil
	}
	if err := os.MkdirAll(g.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(policyFile{Enabled: g.state.enabled, RevocationGen: g.state.revocationGen, AllowedSites: g.state.allowedSites})
	if err != nil {
		return err
	}
	tmp := g.policyPath() + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, g.policyPath()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// State returns a copy of the current gate state; an unreadable policy fails closed.
func (g *Gate) State() (State, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.loadLocked(); err != nil {
		return State{}, err
	}
	st := g.state
	st.allowedSites = slices.Clone(st.allowedSites)
	return st, nil
}

// SetEnabled is the owner opt-in toggle. Turning it off also bumps revocation_gen so live
// tickets fail closed immediately.
func (g *Gate) SetEnabled(enabled bool) error {
	g.mu.Lock()
	if err := g.loadLocked(); err != nil {
		g.mu.Unlock()
		return err
	}
	var taskSpaces []string
	var revoker func(ctx context.Context, reason, sessionID, runtimeID, machine string, taskSpaces []string) error
	revoking := g.state.enabled && !enabled
	if revoking {
		g.state.revocationGen++
		g.lastReason = RevokeReasonGateOff
		taskSpaces, _ = g.snapshotActiveLocked(func(activeSpace) bool { return true })
		revoker = g.revoker
	}
	g.state.enabled = enabled
	g.err = nil
	persistErr := g.persistLocked()
	g.mu.Unlock()
	var revokeErr error
	if revoking && len(taskSpaces) > 0 {
		revokeErr = g.notifyRevocation(revoker, revocation{reason: RevokeReasonGateOff, taskSpaces: taskSpaces})
	}
	if persistErr != nil {
		return persistErr
	}
	return revokeErr
}

// KillSwitch turns the feature off and bumps revocation_gen immediately.
func (g *Gate) KillSwitch() error {
	g.mu.Lock()
	if err := g.loadLocked(); err != nil {
		g.mu.Unlock()
		return err
	}
	g.state.enabled = false
	g.state.revocationGen++
	g.lastReason = RevokeReasonKillSwitch
	taskSpaces, _ := g.snapshotActiveLocked(func(activeSpace) bool { return true })
	revoker := g.revoker
	g.err = nil
	persistErr := g.persistLocked()
	g.mu.Unlock()
	var revokeErr error
	if len(taskSpaces) > 0 {
		revokeErr = g.notifyRevocation(revoker, revocation{reason: RevokeReasonKillSwitch, taskSpaces: taskSpaces})
	}
	if persistErr != nil {
		return persistErr
	}
	return revokeErr
}

// SetAllowedSites replaces the owner's canonical HTTPS site allowlist.
func (g *Gate) SetAllowedSites(sites []string) error {
	g.mu.Lock()
	if err := g.loadLocked(); err != nil {
		g.mu.Unlock()
		return err
	}
	normalized, err := normalizeSites(sites)
	if err != nil {
		g.mu.Unlock()
		return err
	}
	downgraded := false
	for _, old := range g.state.allowedSites {
		if !slices.Contains(normalized, old) {
			downgraded = true
			break
		}
	}
	var taskSpaces []string
	var revoker func(ctx context.Context, reason, sessionID, runtimeID, machine string, taskSpaces []string) error
	if downgraded {
		g.state.revocationGen++
		g.lastReason = RevokeReasonPolicyDowngrade
		taskSpaces, _ = g.snapshotActiveLocked(func(activeSpace) bool { return true })
		revoker = g.revoker
	}
	g.state.allowedSites = normalized
	g.err = nil
	persistErr := g.persistLocked()
	g.mu.Unlock()
	var revokeErr error
	if downgraded && len(taskSpaces) > 0 {
		revokeErr = g.notifyRevocation(revoker, revocation{reason: RevokeReasonPolicyDowngrade, taskSpaces: taskSpaces})
	}
	if persistErr != nil {
		return persistErr
	}
	return revokeErr
}

func readLaunchKey(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(raw))
	if _, err := hex.DecodeString(key); err != nil || len(key) != launchKeyLen {
		return "", errors.New("malformed launch key")
	}
	return key, nil
}

func scopedDigest(domain, runtimeID, sessionID string) (string, error) {
	key, err := readLaunchKey(nodeclient.LaunchKeyPath())
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(domain + "\x00" + runtimeID + "\x00" + sessionID))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// A2ADigest is the existing A2A ticket digest over its own domain separator.
func A2ADigest(runtimeID, sessionID string) (string, error) {
	return scopedDigest(a2aDomain, runtimeID, sessionID)
}

func browserDigest(runtimeID, sessionID string, issued, expires int64, gen uint64) (string, error) {
	key, err := readLaunchKey(nodeclient.LaunchKeyPath())
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(browserDomain + "\x00" + runtimeID + "\x00" + sessionID + "\x00" + browserScope +
		"\x00" + strconv.FormatInt(issued, 10) + "\x00" + strconv.FormatInt(expires, 10) + "\x00" + strconv.FormatUint(gen, 10)))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// MintA2AToken issues the unchanged local runtime A2A ticket.
func MintA2AToken(params json.RawMessage, runtimeID string, daemon, nodeAvailable bool, allow func(string) error) (map[string]string, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if daemon || runtimeID == "" || json.Unmarshal(params, &p) != nil || !runtimeowner.ValidID(p.SessionID) {
		return nil, errors.New("A2A MCP requires a local runtime and a session ID")
	}
	if !nodeAvailable {
		return nil, errors.New("A2A MCP is temporarily unavailable")
	}
	if allow == nil {
		return nil, errors.New("A2A MCP is not available in guest sessions")
	}
	if err := allow(p.SessionID); err != nil {
		return nil, err
	}
	digest, err := A2ADigest(runtimeID, p.SessionID)
	if err != nil {
		return nil, errors.New("A2A MCP authorization is unavailable")
	}
	return map[string]string{"token": runtimeID + ":" + digest}, nil
}

// VerifyA2AToken validates the unchanged A2A ticket format and returns its runtime id.
func VerifyA2AToken(fullToken, sessionID string) (string, bool) {
	runtimeID, token, ok := strings.Cut(fullToken, ":")
	if !ok || !runtimeowner.ValidID(runtimeID) || !runtimeowner.ValidID(sessionID) {
		return "", false
	}
	expected, err := A2ADigest(runtimeID, sessionID)
	if err != nil || !hmac.Equal([]byte(expected), []byte(token)) {
		return "", false
	}
	return runtimeID, true
}

// AllowRuntimeToken is the shared loading, guest and runtime-ask check.
func AllowRuntimeToken(loading bool, guest, mayAsk func() bool) error {
	if loading {
		return errors.New("A2A MCP is temporarily unavailable")
	}
	if guest == nil || guest() || mayAsk == nil || !mayAsk() {
		return errors.New("A2A MCP is not available in guest sessions")
	}
	return nil
}

// MintBrowserTicket issues a short-lived browser ticket from the enabled, non-guest gate state.
func (g *Gate) MintBrowserTicket(runtimeID string, daemon bool, params json.RawMessage, allow func(string) error) (map[string]any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(params, &p); err != nil || !runtimeowner.ValidID(p.SessionID) || daemon || runtimeID == "" || !runtimeowner.ValidID(runtimeID) {
		return nil, errors.New("agent browser MCP requires a local runtime and a session ID")
	}
	st, err := g.State()
	if err != nil {
		return nil, errors.New("agent browser MCP is disabled")
	}
	if !st.enabled {
		return nil, errors.New("agent browser MCP is disabled")
	}
	if allow == nil || allow(p.SessionID) != nil {
		return nil, errors.New("agent browser MCP is not available in this session")
	}
	now := g.clock().Unix()
	expires := now + int64(TicketTTL/time.Second)
	digest, err := browserDigest(runtimeID, p.SessionID, now, expires, st.revocationGen)
	if err != nil {
		return nil, errors.New("agent browser MCP authorization is unavailable")
	}
	token := runtimeID + ":" + strconv.FormatInt(now, 10) + ":" + strconv.FormatInt(expires, 10) + ":" + strconv.FormatUint(st.revocationGen, 10) + ":" + digest
	return map[string]any{"token": token, "expires_at": expires, "revocation_gen": st.revocationGen}, nil
}

type browserTicket struct {
	runtimeID string
	expires   int64
	gen       uint64
}

func parseBrowserTicket(token, sessionID string) (browserTicket, bool) {
	parts := strings.Split(token, ":")
	if len(parts) != 5 {
		return browserTicket{}, false
	}
	runtimeID := parts[0]
	if !runtimeowner.ValidID(runtimeID) || !runtimeowner.ValidID(sessionID) {
		return browserTicket{}, false
	}
	issued, err1 := strconv.ParseInt(parts[1], 10, 64)
	expires, err2 := strconv.ParseInt(parts[2], 10, 64)
	gen, err3 := strconv.ParseUint(parts[3], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || issued <= 0 || expires <= issued || expires-issued > int64(maxTicketTTL/time.Second) {
		return browserTicket{}, false
	}
	expected, err := browserDigest(runtimeID, sessionID, issued, expires, gen)
	if err != nil || !hmac.Equal([]byte(expected), []byte(parts[4])) {
		return browserTicket{}, false
	}
	return browserTicket{runtimeID: runtimeID, expires: expires, gen: gen}, true
}

// Incoming is one mcp.tools or mcp.call request carrying a scoped browser ticket.
type Incoming struct {
	kind      string
	sessionID string
	guest     bool
	token     string
	name      string
	args      json.RawMessage
}

// NewIncoming builds a scoped browser MCP request.
func NewIncoming(kind, sessionID string, guest bool, token, name string, args json.RawMessage) Incoming {
	return Incoming{kind: kind, sessionID: sessionID, guest: guest, token: token, name: name, args: args}
}

// Host supplies the node's runtime, guest, state and hub callbacks.
type Host struct {
	runtime  func(runtimeID, sessionID string) (exists, daemon, owns, known bool)
	runtimes *runtimeowner.Directory
	guest    func(sessionID string) bool
	loaded   func(context.Context) error
	peer     *rpc.Peer
	callHub  func(ctx context.Context, meta map[string]any, out any) error
}

// NewHost builds the node host callbacks for Serve.
func NewHost(runtime func(runtimeID, sessionID string) (exists, daemon, owns, known bool), runtimes *runtimeowner.Directory, guest func(sessionID string) bool, loaded func(context.Context) error, peer *rpc.Peer, callHub func(ctx context.Context, meta map[string]any, out any) error) Host {
	return Host{runtime: runtime, runtimes: runtimes, guest: guest, loaded: loaded, peer: peer, callHub: callHub}
}

func runtimeState(dir *runtimeowner.Directory, runtimeID, sessionID string) (exists, daemon, owns, known bool) {
	h := dir.Runtime(runtimeID)
	owner, _, known := dir.Belongs(sessionID)
	return h != nil, h != nil && h.IsDaemon(), h != nil && owner == h, known
}

// Unavailable is the fail-closed reply shape for an unverified request.
func Unavailable(list bool) any {
	if list {
		return map[string]any{"tools": []proto.Tool{}}
	}
	return proto.TextResult("agent browser requires a verified runtime session", true)
}

func toolList() []proto.Tool {
	return []proto.Tool{
		{
			Name:        permissionmodel.AgentBrowserToolMachines,
			Description: "List the user's computers that are enabled for agent browser access. Changes nothing.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		{
			Name:        permissionmodel.AgentBrowserToolLook,
			Description: "Read the current page snapshot, address and title on one enabled computer in this session's isolated browser task space. Changes nothing.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"machine":{"type":"string","description":"machine id or name from agent_browser_machines"},"slot":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,31}$","description":"optional task-space slot"},"full":{"type":"boolean","description":"read the whole page, not just the viewport"}},"required":["machine"],"additionalProperties":false}`),
		},
		{
			Name:        permissionmodel.AgentBrowserToolRun,
			Description: "Run a bounded browser script in this session's isolated browser task space on one enabled computer. Read-only and mutating scripts are classified separately; mutating runs need an owner-approved policy.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"machine":{"type":"string","description":"machine id or name from agent_browser_machines"},"slot":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,31}$","description":"optional task-space slot"},"script":{"type":"string","maxLength":65536,"description":"async function body with task and page at hand; raw CDP, cookies and secret fill are refused"},"timeout_ms":{"type":"integer","minimum":0,"maximum":120000,"description":"bounded script timeout in milliseconds"}},"required":["machine","script"],"additionalProperties":false}`),
		},
		{
			Name:        permissionmodel.AgentBrowserToolFetchDownload,
			Description: "Copy one exact filename from the target computer's isolated agent task-space download folder into this session's authorized workspace with size and SHA-256 verification.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"machine":{"type":"string","description":"machine id or name from agent_browser_machines"},"slot":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,31}$","description":"optional task-space slot"},"filename":{"type":"string","description":"exact filename in the agent task-space downloads, without a directory"}},"required":["machine","filename"],"additionalProperties":false}`),
		},
	}
}

func validDownloadFilename(filename string) bool {
	if filename == "" || filename == "." || filename == ".." || strings.ContainsAny(filename, "/\\\x00") || filepath.Base(filename) != filename {
		return false
	}
	for i := 0; i < len(filename); i++ {
		if filename[i] < 0x20 || filename[i] == 0x7f {
			return false
		}
	}
	return true
}

func forbiddenRunScript(script string) bool {
	lower := strings.ToLower(script)
	for _, token := range []string{"op://", "browser.cookies", "document.cookie", ".cdp(", "[\"cdp\"]", "takeovertaskspace", "claimtaskspace", "http://", "file://", "javascript:", "data:text", "data:image", "data:application"} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func hasArg(raw json.RawMessage, key string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	for k := range m {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

func decodeStrict(raw json.RawMessage, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("trailing data after arguments")
	}
	return nil
}

func validSlot(s string) bool {
	if len(s) < 1 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || i > 0 && (c == '_' || c == '-')
		if !ok {
			return false
		}
	}
	return true
}

// Serve answers mcp.tools and mcp.call for the scoped browser surface.
func (g *Gate) Serve(ctx context.Context, in Incoming, host Host) any {
	list := in.kind == "mcp.tools"
	st, err := g.State()
	if err != nil || !st.enabled {
		return Unavailable(list)
	}
	ticket, ok := parseBrowserTicket(in.token, in.sessionID)
	now := g.clock().Unix()
	if !ok || ticket.gen != st.revocationGen || now > ticket.expires || now < ticket.expires-int64(TicketTTL/time.Second)-clockSkewSecond {
		return Unavailable(list)
	}
	if in.kind != "mcp.tools" && in.kind != "mcp.call" {
		return Unavailable(false)
	}
	var exists, daemon, owns, known bool
	if host.runtime != nil {
		exists, daemon, owns, known = host.runtime(ticket.runtimeID, in.sessionID)
	} else if host.runtimes != nil {
		exists, daemon, owns, known = runtimeState(host.runtimes, ticket.runtimeID, in.sessionID)
	}
	if !exists || daemon || known && !owns || !list && (!known || !owns) {
		if g.hasActiveSession(in.sessionID) && (!exists || !known || !owns) {
			_ = g.RevokeSession(ctx, in.sessionID, RevokeReasonSessionClosed)
		}
		return Unavailable(list)
	}
	if in.guest || host.guest == nil || host.guest(in.sessionID) {
		return Unavailable(list)
	}
	if host.loaded == nil || host.loaded(ctx) != nil {
		return Unavailable(list)
	}
	if list {
		return map[string]any{"tools": toolList()}
	}
	if strings.HasPrefix(in.name, "browser.cookies.") || strings.Contains(strings.ToLower(in.name), "cdp") {
		return proto.TextResult("raw CDP commands and browser cookie tools are not available to agents", true)
	}
	action, ok := permissionmodel.AgentBrowserActionForTool(in.name)
	if !ok {
		return proto.TextResult("tool is not available for read-only agent browser access", true)
	}
	if hasArg(in.args, "session") {
		return proto.TextResult("agent browser rejects a caller-supplied session argument", true)
	}
	meta := map[string]any{
		"action": action, "session_id": in.sessionID, "runtime_id": ticket.runtimeID,
		"allowed_sites": slices.Clone(st.allowedSites),
	}
	machine, slot := "", ""
	switch action {
	case permissionmodel.AgentBrowserActionMachines:
		var p struct{}
		if err := decodeStrict(in.args, &p); err != nil {
			return proto.TextResult("bad arguments: "+err.Error(), true)
		}
	case permissionmodel.AgentBrowserActionLook:
		var p struct {
			Machine string `json:"machine"`
			Slot    string `json:"slot"`
			Full    bool   `json:"full"`
		}
		if err := decodeStrict(in.args, &p); err != nil {
			return proto.TextResult("bad arguments: "+err.Error(), true)
		}
		p.Machine = strings.TrimSpace(p.Machine)
		p.Slot = strings.TrimSpace(p.Slot)
		if p.Machine == "" {
			return proto.TextResult("give the machine id or name from agent_browser_machines", true)
		}
		if p.Slot != "" && !validSlot(p.Slot) {
			return proto.TextResult("slot must match [a-z0-9][a-z0-9_-]{0,31}", true)
		}
		machine, slot = p.Machine, p.Slot
		meta["machine"], meta["slot"], meta["full"] = p.Machine, p.Slot, p.Full
	case permissionmodel.AgentBrowserActionRun:
		var p struct {
			Machine   string `json:"machine"`
			Slot      string `json:"slot"`
			Script    string `json:"script"`
			TimeoutMS int    `json:"timeout_ms"`
		}
		if err := decodeStrict(in.args, &p); err != nil {
			return proto.TextResult("bad arguments: "+err.Error(), true)
		}
		p.Machine = strings.TrimSpace(p.Machine)
		p.Slot = strings.TrimSpace(p.Slot)
		if p.Machine == "" {
			return proto.TextResult("give the machine id or name from agent_browser_machines", true)
		}
		if p.Slot != "" && !validSlot(p.Slot) {
			return proto.TextResult("slot must match [a-z0-9][a-z0-9_-]{0,31}", true)
		}
		if strings.TrimSpace(p.Script) == "" {
			return proto.TextResult("give script: the body of an async function, with task and page at hand", true)
		}
		if len(p.Script) > 64<<10 {
			return proto.TextResult("script is too large", true)
		}
		if p.TimeoutMS < 0 || p.TimeoutMS > 120000 {
			return proto.TextResult("timeout_ms must be between 0 and 120000", true)
		}
		if forbiddenRunScript(p.Script) {
			return proto.TextResult("raw CDP commands, browser cookies, op:// secret fill and disallowed URL schemes are not available to agents", true)
		}
		machine, slot = p.Machine, p.Slot
		meta["machine"], meta["slot"], meta["script"], meta["timeout_ms"] = p.Machine, p.Slot, p.Script, p.TimeoutMS
	case permissionmodel.AgentBrowserActionDownload:
		var p struct {
			Machine  string `json:"machine"`
			Slot     string `json:"slot"`
			Filename string `json:"filename"`
		}
		if err := decodeStrict(in.args, &p); err != nil {
			return proto.TextResult("bad arguments: "+err.Error(), true)
		}
		p.Machine = strings.TrimSpace(p.Machine)
		p.Slot = strings.TrimSpace(p.Slot)
		if p.Machine == "" {
			return proto.TextResult("give the machine id or name from agent_browser_machines", true)
		}
		if p.Slot != "" && !validSlot(p.Slot) {
			return proto.TextResult("slot must match [a-z0-9][a-z0-9_-]{0,31}", true)
		}
		if !validDownloadFilename(p.Filename) {
			return proto.TextResult("give the exact filename in the agent task space, without a directory", true)
		}
		machine, slot = p.Machine, p.Slot
		meta["machine"], meta["slot"], meta["filename"] = p.Machine, p.Slot, p.Filename
	}
	tracked := action == permissionmodel.AgentBrowserActionLook || action == permissionmodel.AgentBrowserActionRun || action == permissionmodel.AgentBrowserActionDownload
	if tracked {
		if !g.trackActive(in.sessionID, ticket.runtimeID, machine, slot, st.revocationGen) {
			return proto.TextResult("agent browser request was revoked", true)
		}
	} else if !g.liveGen(st.revocationGen) {
		return proto.TextResult("agent browser request was revoked", true)
	}
	call := host.callHub
	if call == nil && host.peer != nil {
		peer := host.peer
		call = func(ctx context.Context, meta map[string]any, out any) error {
			return peer.Call(ctx, NodeMethod, meta, out)
		}
	}
	if call == nil {
		return proto.TextResult("agent browser is temporarily unavailable", true)
	}
	var res proto.ToolResult
	err = call(ctx, meta, &res)
	if fenceErr := g.reclaimFencedCall(ctx, in.sessionID, ticket.runtimeID, machine, slot, st.revocationGen, tracked); fenceErr != nil {
		return proto.TextResult("agent browser request was revoked", true)
	}
	if err != nil {
		return proto.TextResult("agent browser is temporarily unavailable", true)
	}
	return res
}

// ServeNode answers a node runtime's scoped browser MCP request, binding the Hub revocation
// callback so kill-switch, gate-off and policy-downgrade cleanups reach the Hub tracker.
func ServeNode(ctx context.Context, g *Gate, runtimes *runtimeowner.Directory, guest func(string) bool, loaded func(context.Context) error, peer *rpc.Peer, in Incoming) any {
	if peer != nil {
		g.SetRevoker(func(ctx context.Context, reason, sessionID, runtimeID, machine string, taskSpaces []string) error {
			meta := map[string]any{
				"action": "agent.browser.revoke", "session_id": sessionID, "runtime_id": runtimeID,
				"reason": reason, "task_spaces": taskSpaces,
			}
			if machine != "" {
				meta["machine"] = machine
			}
			var res proto.ToolResult
			return peer.Call(ctx, NodeMethod, meta, &res)
		})
	}
	return g.Serve(ctx, in, NewHost(nil, runtimes, guest, loaded, peer, nil))
}
