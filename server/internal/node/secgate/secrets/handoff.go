package secrets

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretref/scrub"
)

// The hand-off to one Agent run (docs/extensions/secret-providers.md "The hand-off to one Agent run", #3962): after
// the user approved the card, the manager that connects this computer asks this node for a one-time key
// (secret.stage {check}), seals the values to it and stages them here (secret.stage {key_id, sealed}), for a one-time
// ticket. Whatever relays the manager's connection (the hub, for a Persona Link or a mesh computer) sees no value. The
// Agent's start carries only the ticket (session.start's secret_ticket); its start command runs `personad launch
// --ticket <ticket> …`, which fetches them from node.sock with this machine's launch key and execs the Agent with them
// in its environment. They are never on a command line, typed into a pane, or written to disk by Persona.
//
// A key and a ticket each work once and for at most proto.SecretStageKeep; the first start that names a ticket takes
// it, and an engine's resume after a restart, a later turn or another Agent starts without the values. The process
// (every connection's Node in it: attach makes one per manager connection) keeps the values it was handed, the last
// scrub.SecretScrubMost, to hide them in everything it sends: a best-effort guard, since the Agent may still write
// a value into its own files on this computer.

// stageMost bounds the keys and the tickets waiting at once. The number of handed-over values the process
// keeps hiding is scrub.SecretScrubMost.
const stageMost = 32

type stagedSecrets struct {
	env      []proto.SecretEnvVar
	expires  time.Time
	reserved bool // a start named it: no other start may (Reserve)
	// fill: a browser call's values (secret.stage with fill, fill.go), in its items' order: only browser.call
	// takes them (TakeFill), never a start, and they are not hidden in everything the process sends (they may be short).
	fill   bool
	values [][]byte
}

type stageKey struct {
	priv    *ecdh.PrivateKey
	expires time.Time
}

// Stage holds stage keys, staged hand-offs and the values it hides. The program uses the one of Process.
type Stage struct {
	mu     sync.Mutex
	keys   map[string]stageKey      // by key id
	staged map[string]stagedSecrets // by ticket
	scrub  *scrub.SecretScrubber
}

func newStage() *Stage {
	return &Stage{keys: map[string]stageKey{}, staged: map[string]stagedSecrets{}, scrub: scrub.NewSecretScrubber()}
}

var processStage = sync.OnceValue(newStage)

// Process is the process's hand-offs, shared by every connection's Node: a value staged under one connection is still
// hidden, and its ticket still good, after the manager reconnects.
func Process() *Stage { return processStage() }

// Scrubber returns a read-only view of the values handed over so far; callers can hide output but cannot add or wipe.
func (s *Stage) Scrubber() scrub.ReadOnly { return s.scrub.ReadOnly() }

// Announced is announced without what only a resident node may offer (Link, personad node --attach): its process
// outlives a connection, so the values it hides stay hidden when its manager reconnects. A node that serves one
// connection (--stdio) would forget them while its Agents still run.
func Announced(announced []string, resident bool) []string {
	announced = slices.Clone(announced)
	if resident {
		return announced
	}
	return slices.DeleteFunc(announced, func(c string) bool {
		return c == nodeproto.SecretEnv || c == nodeproto.BrowserSecretFill || c == nodeproto.SecretEnvLaunchers ||
			c == nodeproto.ComputerSecretFill
	})
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Answer answers secret.stage: to a check, a one-time key; to a hand-off sealed to one, a one-time ticket. It zeroes
// params, as Run does. resident says whether the node outlives its connection: only such a node keeps hiding the values
// after a reconnect (Announced).
func (s *Stage) Answer(params json.RawMessage, resident bool) (any, error) {
	var p proto.SecretStageParams
	err := json.Unmarshal(params, &p)
	clear(params)
	if err != nil {
		return nil, err
	}
	if !resident {
		return nil, errors.New("secret.stage: only a resident node (Persona Link, personad node --attach) takes hand-offs")
	}
	if runtime.GOOS == "windows" {
		// personad launch stays alive as claude's parent there (osproc.Exec), holding the values for the run.
		return nil, errors.New("secret.stage: secrets are not handed to Agents on Windows yet")
	}
	now := time.Now()
	if p.Fill && !p.Check {
		return s.stageFill(p, now)
	}
	if p.Check {
		s.mu.Lock()
		s.dropExpired(now)
		busy := len(s.keys) >= stageMost
		s.mu.Unlock()
		if busy {
			return nil, errors.New("secret.stage: too many hand-offs at once")
		}
		priv, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		id, err := randomHex(16)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.dropExpired(now)
		if len(s.keys) >= stageMost {
			s.mu.Unlock()
			return nil, errors.New("secret.stage: too many hand-offs at once")
		}
		s.keys[id] = stageKey{priv: priv, expires: now.Add(proto.SecretStageKeep)}
		s.mu.Unlock()
		return proto.SecretStageResult{Key: base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), KeyID: id}, nil
	}
	s.mu.Lock()
	k, ok := s.keys[p.KeyID]
	delete(s.keys, p.KeyID) // one use, opened or not
	s.mu.Unlock()
	if !ok || now.After(k.expires) {
		return nil, errors.New("secret.stage: the key is unknown, used or expired: ask for a new one")
	}
	env, err := proto.OpenSecretEnv(k.priv, p.KeyID, p.Sealed)
	clear(p.Sealed)
	if err != nil {
		return nil, errors.New("secret.stage: " + err.Error())
	}
	if err := checkSecretEnv(env); err != nil {
		clearEnv(env)
		return nil, err
	}
	ticket, err := randomHex(32)
	if err != nil {
		clearEnv(env)
		return nil, err
	}
	expires := now.Add(proto.SecretStageKeep)
	s.mu.Lock()
	s.dropExpired(now)
	if len(s.staged) >= stageMost {
		s.mu.Unlock()
		clearEnv(env)
		return nil, errors.New("secret.stage: too many hand-offs at once")
	}
	s.staged[ticket] = stagedSecrets{env: env, expires: expires}
	s.mu.Unlock()
	for _, v := range env { // staged: hidden from now on, the start's own output included
		s.scrub.Add(v.Value)
	}
	time.AfterFunc(proto.SecretStageKeep, func() { s.take(ticket, false) }) // not used in time: gone
	return proto.SecretStageResult{Ticket: ticket, ExpiresAt: expires.UTC()}, nil
}

func checkSecretEnv(env []proto.SecretEnvVar) error {
	if len(env) == 0 || len(env) > proto.SecretEnvMost {
		return errors.New("secret.stage: 1 to 8 variables")
	}
	seen := map[string]bool{}
	for i, v := range env {
		label := "variable " + strconv.Itoa(i+1) // never the name: a value swapped into its place could read as one
		if why := compat.SecretEnvNameProblem(v.Name); why != "" {
			return errors.New("secret.stage: " + label + ": " + why)
		}
		if seen[v.Name] {
			return errors.New("secret.stage: " + label + " twice")
		}
		seen[v.Name] = true
		if len(v.Value) < proto.SecretEnvValueLeast || len(v.Value) > proto.SecretEnvValueMost || bytes.IndexByte(v.Value, 0) >= 0 {
			return errors.New("secret.stage: " + label + ": a value of 16 bytes to 16 KB without NUL")
		}
	}
	return nil
}

func clearEnv(env []proto.SecretEnvVar) {
	for _, v := range env {
		clear(v.Value)
	}
}

func (s *Stage) dropExpired(now time.Time) {
	for t, st := range s.staged {
		if now.After(st.expires) {
			clearEnv(st.env)
			clearValues(st.values)
			delete(s.staged, t)
		}
	}
	for id, k := range s.keys {
		if now.After(k.expires) {
			delete(s.keys, id)
		}
	}
}

// take removes ticket's values and returns them (use: the caller zeroes them after use); nil when it is unknown,
// used, expired or no start's yet (a ticket fetched before its start named it was not fetched by that start). Without
// use, or with nothing returned, they are zeroed here.
func (s *Stage) take(ticket string, use bool) []proto.SecretEnvVar {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[ticket]
	delete(s.staged, ticket)
	if !ok {
		return nil
	}
	if !use || !st.reserved || st.fill || time.Now().After(st.expires) { // only for the start that named it
		clearEnv(st.env)
		clearValues(st.values)
		return nil
	}
	return st.env
}

// has: ticket is staged, good now and no start's yet (session.start checks before it starts; the start reserves it).
func (s *Stage) has(ticket string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[ticket]
	return ok && !st.reserved && !st.fill && time.Now().Before(st.expires)
}

// reserve gives ticket to the start that names it first: false when it is unknown, expired or another start has it.
func (s *Stage) reserve(ticket string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[ticket]
	if !ok || st.reserved || st.fill || time.Now().After(st.expires) {
		return false
	}
	st.reserved = true
	s.staged[ticket] = st
	return true
}

// errTicketGone is a start's ticket that is not staged here (unknown, used, expired, or another start's).
var errTicketGone = errors.New("the values approved for this start are no longer here (the card was answered more than two minutes ago, or they were used): approve it again")

// Env answers node.sock's secret.env: ticket's variables for a request that offers key, the machine's launch key, the
// ticket used up. A request without the key gets the same error whatever it names, and leaves the ticket.
func (s *Stage) Env(ticket, offered, key string, logf func(string, ...any)) map[string]any {
	if subtle.ConstantTimeCompare([]byte(offered), []byte(key)) != 1 {
		logf("secret.env refused: the request did not carry this machine's launch key")
		return map[string]any{"error": "refused: the values go only to a personad launch that can read this machine's launch key"}
	}
	env := s.take(ticket, true)
	if env == nil {
		return map[string]any{"error": errTicketGone.Error()}
	}
	out := make([]string, 0, len(env))
	for _, v := range env {
		out = append(out, v.Name+"="+string(v.Value))
	}
	clearEnv(env)
	logf("secret.env: %d variable(s) handed to a start", len(out))
	return map[string]any{"env": out}
}

// FetchEnv is ticket's variables (NAME=value) from the local node, for the process about to exec the Agent, which
// shows the machine's launch key. The names are checked again here: the process that execs is the last to see them.
func FetchEnv(ctx context.Context, ticket, launchKey string) ([]string, error) {
	line, err := nodeclient.Dial(ctx, nodeclient.Request{Kind: "secret.env", Ticket: ticket, LaunchKey: launchKey})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Env   []string `json:"env"`
		Error string   `json:"error"`
	}
	err = json.Unmarshal(line, &resp)
	clear(line)
	if err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	for _, kv := range resp.Env {
		name, _, _ := strings.Cut(kv, "=")
		if why := compat.SecretEnvNameProblem(name); why != "" {
			return nil, errors.New("a variable the node gave: " + why) // never the name (checkSecretEnv)
		}
	}
	return resp.Env, nil
}
