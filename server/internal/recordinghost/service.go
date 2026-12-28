package recordinghost

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
)

// captureHostProvider is the narrow set of Assistant-owned host capabilities
// the recording seams need. The composition root supplies the Assistant's
// ports; the extension manager itself never implements it.
type HostPorts interface {
	HostAudioStore() (any, error)
	HostSessionPort() any
	HostTranscriptionTarget(ctx context.Context) (ref, pinnedInstall string, err error)
}

type capturePrivateRouteProvider interface {
	HostSessionHandler() (prefix string, handler http.Handler)
}

// Deps are the typed, narrow capabilities the service needs. None is the whole
// manager: each is one host fact or one provider the composition root owns.
type config struct {
	// ID is the single extension this service serves. The host calls every id;
	// the service compares against ID itself. Empty serves moduleID.
	ID string
	// Dir is the host's private state directory for sockets.
	Dir string
	// Logf writes host log lines.
	Logf func(format string, args ...any)
	// Target is the authoritative transcription-choice resolver (may be nil).
	Target func(ctx context.Context) (ref, pinnedInstall string, err error)
	// MeetingChoice is the assistant-bus fallback used when Target is nil.
	MeetingChoice func(ctx context.Context) (assistantwire.MeetingTranscriptionChoice, bool)
	// Relay dials the generic transcription extension point.
	Relay TranscriptionRelay
	// Instances reads running-instance facts.
	Instances InstanceReader
	// OwnerActions is the durable one-time grant store; nil fails closed.
	OwnerActions OwnerActions
	// Provider returns the Assistant host ports (nil when recording is absent).
	Provider func() HostPorts
	// CandidateSelected reports the C5d writer-selection seal for run env.
	CandidateSelected func() bool
	// ActivateRun performs candidate activation after the run is up.
	ActivateRun func(id, runID string)
}

// TranscriptionRelay is the generic transcription extension point implemented
// by extmgr and shared with voice/meeting transcription.
type TranscriptionRelay interface {
	TranscriptionInstall(ref string) string
	TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error)
	TranscriptionDial(ctx context.Context, ref string) (conn *websocket.Conn, done func(), err error)
}

// InstanceReader reads facts about a running extension process.
type InstanceReader interface {
	InstanceGeneration(id string) uint64
	InstanceStorageKey(id string) string
	InstanceScopeGranted(id, scope string) bool
}

// runCredential is the current run's capture token and run id, kept per served
// extension. It is replaced on every run and cleared on revoke.
type runCredential struct {
	runID string
	token string
}

// Service owns the recording module's private bridges and run credentials.
type Service struct {
	deps config

	transcription *transcriptionBridge
	audio         *audioBridge
	session       *sessionBridge

	mu    sync.Mutex
	creds map[string]runCredential

	targetMu sync.RWMutex
	target   func(ctx context.Context) (ref, pinned string, err error)
}

// SetTarget replaces the authoritative transcription resolver.
func (s *Service) SetTarget(target func(context.Context) (string, string, error)) {
	s.targetMu.Lock()
	s.target = target
	s.targetMu.Unlock()
}

func (s *Service) currentTarget(ctx context.Context) (string, string, error) {
	s.targetMu.RLock()
	t := s.target
	mc := s.deps.MeetingChoice
	s.targetMu.RUnlock()
	if t != nil {
		return t(ctx)
	}
	if mc == nil {
		return "", "", ErrBridgeTargetUnavailable
	}
	choice, ok := mc(ctx)
	if !ok {
		return "", "", ErrBridgeTargetUnavailable
	}
	if choice.Extension == "" {
		return "", "", nil
	}
	return "", "", fmt.Errorf("%w: external transcription extension %q must be resolved with its persisted installation pin via the authoritative target", ErrBridgeTargetUnavailable, choice.Extension)
}

// Option configures optional host capabilities.
type Option func(*config)

func WithLogf(f func(string, ...any)) Option { return func(c *config) { c.Logf = f } }
func WithTarget(f func(context.Context) (string, string, error)) Option {
	return func(c *config) { c.Target = f }
}
func WithMeetingChoice(f func(context.Context) (assistantwire.MeetingTranscriptionChoice, bool)) Option {
	return func(c *config) { c.MeetingChoice = f }
}
func WithRelay(r TranscriptionRelay) Option           { return func(c *config) { c.Relay = r } }
func WithInstances(i InstanceReader) Option           { return func(c *config) { c.Instances = i } }
func WithOwnerActions(o OwnerActions) Option          { return func(c *config) { c.OwnerActions = o } }
func WithProvider(p func() HostPorts) Option          { return func(c *config) { c.Provider = p } }
func WithCandidateSelected(f func() bool) Option      { return func(c *config) { c.CandidateSelected = f } }
func WithActivateRun(f func(id, runID string)) Option { return func(c *config) { c.ActivateRun = f } }

// New builds the service. Start launches the sockets before extension
// processes are started.
func New(id, dir string, opts ...Option) *Service {
	cfg := config{ID: id, Dir: dir}
	for _, o := range opts {
		o(&cfg)
	}
	return &Service{deps: cfg, creds: map[string]runCredential{}, target: cfg.Target}
}

func (s *Service) serves(id string) bool { return id != "" && id == s.deps.ID }

// ---- Host adapter (passed to the bridge constructors) ----

func (s *Service) DataDir() string { return s.deps.Dir }

func (s *Service) Logf(format string, args ...any) {
	if s.deps.Logf != nil {
		s.deps.Logf(format, args...)
	}
}

func (s *Service) MeetingChoice(ctx context.Context) (assistantwire.MeetingTranscriptionChoice, bool) {
	if s.deps.MeetingChoice != nil {
		return s.deps.MeetingChoice(ctx)
	}
	return assistantwire.MeetingTranscriptionChoice{}, false
}

func (s *Service) TranscriptionInstall(ref string) string {
	if s.deps.Relay != nil {
		return s.deps.Relay.TranscriptionInstall(ref)
	}
	return ""
}

func (s *Service) TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error) {
	if s.deps.Relay != nil {
		return s.deps.Relay.TranscriptionInfo(ctx, ref)
	}
	return extwire.TranscriptionInfo{}, ErrBridgeTargetUnavailable
}

func (s *Service) TranscriptionDial(ctx context.Context, ref string) (*websocket.Conn, func(), error) {
	if s.deps.Relay != nil {
		return s.deps.Relay.TranscriptionDial(ctx, ref)
	}
	return nil, nil, ErrBridgeTargetUnavailable
}

func (s *Service) InstanceStorageKey(id string) string {
	if s.deps.Instances != nil {
		return s.deps.Instances.InstanceStorageKey(id)
	}
	return id
}

func (s *Service) InstanceScopeGranted(id, scope string) bool {
	if s.deps.Instances != nil {
		return s.deps.Instances.InstanceScopeGranted(id, scope)
	}
	return false
}

func (s *Service) InstanceGeneration(id string) uint64 {
	if s.deps.Instances != nil {
		return s.deps.Instances.InstanceGeneration(id)
	}
	return 0
}

func (s *Service) ownerActions() OwnerActions { return s.deps.OwnerActions }

// runBinding returns the installed storage key and the session grant generation.
func (s *Service) runBinding(id string) (storageKey, generation string) {
	storageKey = s.InstanceStorageKey(id)
	if s.session != nil {
		generation = s.session.generationOf(id)
	}
	return storageKey, generation
}

// ---- lifecycle ----

// Start launches the three private seams once a provider exists. It returns the
// writer-lease admission gate the manager wires into its audio socket path.
func (s *Service) Start() (admission func() (func(), bool)) {
	if s == nil {
		return nil
	}
	var provider HostPorts
	if s.deps.Provider != nil {
		provider = s.deps.Provider()
	}
	if provider == nil {
		return nil
	}
	if enter, ok := provider.(interface{ EnterAudioStream() (func(), bool) }); ok {
		admission = enter.EnterAudioStream
	}
	target := s.deps.Target
	if target == nil {
		target = provider.HostTranscriptionTarget
	}
	s.SetTarget(target)
	if b, err := startTranscriptionBridge("", s, s.currentTarget, s.deps.ID); err != nil {
		s.Logf("recording transcription bridge: %v", err)
	} else {
		s.transcription = b
	}
	audioPath := filepath.Join(s.DataDir(), "audio-bridge.sock")
	if b, err := startAudioBridge(audioPath, &audioDispatcher{provider: provider}, s.Logf, s.deps.ID); err != nil {
		s.Logf("recording audio bridge: %v", err)
	} else {
		s.audio = b
	}
	rawSession := provider.HostSessionPort()
	port, ok := rawSession.(sessionBridgeBackend)
	if !ok {
		s.Logf("recording session bridge: Assistant returned no compatible session port")
		return admission
	}
	sessionPath := filepath.Join(s.DataDir(), "session-bridge.sock")
	session, err := startSessionBridge(sessionPath, port, s.Logf, s.deps.ID)
	if err != nil {
		s.Logf("recording session bridge: %v", err)
		return admission
	}
	s.session = session
	session.servedID = s.deps.ID
	s.installSessionC5c2(session, provider)
	if routes, ok := provider.(capturePrivateRouteProvider); ok {
		prefix, handler := routes.HostSessionHandler()
		session.mountAuthenticated(prefix, handler)
	}
	return admission
}

// Close stops every seam and revokes all grants.
func (s *Service) Close() {
	if s == nil {
		return
	}
	if s.audio != nil {
		s.audio.Close()
	}
	if s.session != nil {
		s.session.Close()
	}
	if s.transcription != nil {
		s.transcription.Close()
	}
}

// BindRun injects per-run credentials for the served id. The manager calls it
// for every extension; other ids are ignored.
func (s *Service) BindRun(id string, spec *host.Spec) {
	if s == nil || spec == nil || !s.serves(id) {
		return
	}
	if s.transcription != nil {
		s.transcription.bindRun(id, spec)
	}
	if s.audio != nil {
		s.audio.bindRun(id, spec)
	}
	if s.session != nil {
		s.session.bindRun(id, spec)
	}
	s.bindCaptureToken(id, spec)
}

// RevokeRun drops every grant and credential for one id. The manager calls it
// both before and after stopping the process; the second call is the backstop
// for tokens minted during shutdown.
func (s *Service) RevokeRun(id string) {
	if s == nil || !s.serves(id) {
		return
	}
	if s.transcription != nil {
		s.transcription.revokeExtension(id)
	}
	if s.audio != nil {
		s.audio.revokeExtension(id)
	}
	if s.session != nil {
		s.session.revokeExtension(id)
	}
	s.clearCredential(id)
}

// ChoiceChanged ends transcription jobs whose contribution is no longer chosen.
func (s *Service) ChoiceChanged() {
	if s.transcription != nil {
		s.transcription.choiceChanged()
	}
}

// RunCredential returns the current run token for a live generation. It backs
// the candidate admission path that still lives in the manager until the
// writer-switch PR moves it here.
func (s *Service) RunCredential(id string, generation uint64) (runID, token string, ok bool) {
	if !s.serves(id) {
		return "", "", false
	}
	s.mu.Lock()
	c := s.creds[id]
	s.mu.Unlock()
	if c.runID == "" || c.token == "" || generation == 0 {
		return "", "", false
	}
	return c.runID, c.token, true
}

// RunBinding returns the storage key and session generation for handoff refs.
func (s *Service) RunBinding(id string) (storageKey, generation string) {
	if !s.serves(id) {
		return "", ""
	}
	return s.runBinding(id)
}

func (s *Service) storeCredential(id, runID, token string) {
	s.mu.Lock()
	s.creds[id] = runCredential{runID: runID, token: token}
	s.mu.Unlock()
}

func (s *Service) clearCredential(id string) {
	s.mu.Lock()
	delete(s.creds, id)
	s.mu.Unlock()
}

// WaitActive blocks until the transcription bridge has want live sessions.
func (s *Service) WaitActive(ctx context.Context, want int) error {
	if s.transcription == nil {
		return nil
	}
	return s.transcription.waitActive(ctx, want)
}
