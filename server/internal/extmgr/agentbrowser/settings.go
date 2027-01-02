package agentbrowser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	policyFileName         = "agent-browser-policy.json"
	maxPolicyBytes         = 64 << 10
	maxPolicyWriteBytes    = 64 << 10
	maxPolicyMachines      = 1024
	maxPolicyOriginEntries = 256
	defaultPolicyPreset    = permissionmodel.PresetStrictControl
)

// ErrInvalidPolicy marks owner policy input that failed closed validation.
var ErrInvalidPolicy = errors.New("agent browser policy is invalid")

var errPolicyPersist = errors.New("agent browser policy persistence failed")

var errPolicyKillSwitchExhausted = errors.New("agent browser revocation generation is exhausted")

// trackOverrides carries optional per-track tier overrides applied on top of the chosen preset.
// Empty fields inherit the preset. Values must be valid closed-set tiers.
type trackOverrides struct {
	WorkspaceTier          string `json:"workspace_tier,omitempty"`
	MoneySpending          string `json:"money_spending,omitempty"`
	HealthPrivacy          string `json:"health_privacy,omitempty"`
	SpeakingAsOwner        string `json:"speaking_as_owner,omitempty"`
	PasswordsLogin         string `json:"passwords_login,omitempty"`
	SecondFactor           string `json:"second_factor,omitempty"`
	DevicePhysicalLock     string `json:"device_physical_lock,omitempty"`
	PolicySettingsMutation string `json:"policy_settings_mutation,omitempty"`
}

func (t trackOverrides) clone() trackOverrides { return t }

// policyState is the persisted owner policy state. The zero value is disabled.
type policyState struct {
	Enabled        bool                       `json:"enabled"`
	Machines       map[string]bool            `json:"machines,omitempty"`
	Preset         permissionmodel.PresetName `json:"preset"`
	Tracks         trackOverrides             `json:"tracks"`
	AllowedOrigins []string                   `json:"allowed_origins,omitempty"`
	RevocationGen  uint64                     `json:"revocation_gen,omitempty"`
}

// effectivePolicyView is the server-resolved preset and policy projection.
type effectivePolicyView struct {
	Preset permissionmodel.PresetName `json:"preset"`
	permissionmodel.Policy
}

// policyView is the authoritative owner-facing settings projection. No client re-derivation is needed.
type policyView struct {
	Enabled           bool                       `json:"enabled"`
	Machines          map[string]bool            `json:"machines"`
	Preset            permissionmodel.PresetName `json:"preset"`
	Tracks            trackOverrides             `json:"tracks"`
	AllowedOrigins    []string                   `json:"allowed_origins"`
	RevocationGen     uint64                     `json:"revocation_gen"`
	EffectivePolicy   effectivePolicyView        `json:"effective_policy"`
	EffectiveMachines map[string]bool            `json:"effective_machines"`
}

// policyPatch is a strict partial update of the owner policy settings.
type policyPatch struct {
	Enabled        *bool           `json:"enabled,omitempty"`
	Machines       map[string]bool `json:"machines,omitempty"`
	Preset         *string         `json:"preset,omitempty"`
	Tracks         *trackOverrides `json:"tracks,omitempty"`
	AllowedOrigins *[]string       `json:"allowed_origins,omitempty"`
}

type policyChanges struct {
	disabledAll      bool
	disabledMachines []string
	cancelled        int
}

func defaultPolicyState() policyState {
	return policyState{Preset: defaultPolicyPreset}
}

func cloneMachines(in map[string]bool) map[string]bool {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func clonePolicyState(st policyState) policyState {
	st.Machines = cloneMachines(st.Machines)
	st.AllowedOrigins = slices.Clone(st.AllowedOrigins)
	return st
}

func validateTrackValue(name, value string, valid func() bool) error {
	if value == "" {
		return nil
	}
	if !valid() {
		return fmt.Errorf("%w: invalid %s tier", ErrInvalidPolicy, name)
	}
	return nil
}

func validateTracks(t trackOverrides) error {
	checks := []error{
		validateTrackValue("workspace", t.WorkspaceTier, func() bool {
			return permissionmodel.WorkspaceTier(t.WorkspaceTier).Valid()
		}),
		validateTrackValue("money_spending", t.MoneySpending, func() bool {
			return permissionmodel.PersonalTier(t.MoneySpending).Valid()
		}),
		validateTrackValue("health_privacy", t.HealthPrivacy, func() bool {
			return permissionmodel.PersonalTier(t.HealthPrivacy).Valid()
		}),
		validateTrackValue("speaking_as_owner", t.SpeakingAsOwner, func() bool {
			return permissionmodel.PersonalTier(t.SpeakingAsOwner).Valid()
		}),
		validateTrackValue("passwords_login", t.PasswordsLogin, func() bool {
			return permissionmodel.CredentialTier(t.PasswordsLogin).Valid()
		}),
		validateTrackValue("second_factor", t.SecondFactor, func() bool {
			return permissionmodel.CredentialTier(t.SecondFactor).Valid()
		}),
		validateTrackValue("device_physical_lock", t.DevicePhysicalLock, func() bool {
			return permissionmodel.CredentialTier(t.DevicePhysicalLock).Valid()
		}),
		validateTrackValue("policy_settings_mutation", t.PolicySettingsMutation, func() bool {
			return permissionmodel.CredentialTier(t.PolicySettingsMutation).Valid()
		}),
	}
	return errors.Join(checks...)
}

func resolvePolicy(st policyState) (permissionmodel.Policy, error) {
	preset, ok := permissionmodel.Preset(st.Preset)
	if !ok {
		return permissionmodel.Policy{}, errors.New("agent browser policy preset is unavailable")
	}
	p := permissionmodel.ClonePolicy(preset)
	t := st.Tracks
	if t.WorkspaceTier != "" {
		p.Workspace.Tier = permissionmodel.WorkspaceTier(t.WorkspaceTier)
		if p.Workspace.Tier != permissionmodel.WorkspaceFullAccess {
			p.Workspace.ConfirmHighRiskChanges = true
		}
	}
	if t.MoneySpending != "" {
		p.Personal.MoneySpending.Tier = permissionmodel.PersonalTier(t.MoneySpending)
	}
	if t.HealthPrivacy != "" {
		p.Personal.HealthPrivacy.Tier = permissionmodel.PersonalTier(t.HealthPrivacy)
	}
	if t.SpeakingAsOwner != "" {
		p.Personal.SpeakingAsOwner.Tier = permissionmodel.PersonalTier(t.SpeakingAsOwner)
	}
	if t.PasswordsLogin != "" {
		p.Credentials.PasswordsLogin.Tier = permissionmodel.CredentialTier(t.PasswordsLogin)
	}
	if t.SecondFactor != "" {
		p.Credentials.SecondFactor.Tier = permissionmodel.CredentialTier(t.SecondFactor)
	}
	if t.DevicePhysicalLock != "" {
		p.Credentials.DevicePhysicalLock.Tier = permissionmodel.CredentialTier(t.DevicePhysicalLock)
	}
	if t.PolicySettingsMutation != "" {
		p.Credentials.PolicySettingsMutation.Tier = permissionmodel.CredentialTier(t.PolicySettingsMutation)
	}
	if err := permissionmodel.ValidatePolicy(p); err != nil {
		return permissionmodel.Policy{}, err
	}
	return p, nil
}

func normalizePolicyState(st policyState) (policyState, error) {
	if !st.Preset.Selectable() {
		return policyState{}, fmt.Errorf("%w: preset must be strict_control, developer_velocity or full_custody", ErrInvalidPolicy)
	}
	if len(st.Machines) > maxPolicyMachines {
		return policyState{}, fmt.Errorf("%w: too many machine switches", ErrInvalidPolicy)
	}
	for machine := range st.Machines {
		if !idRe.MatchString(machine) {
			return policyState{}, fmt.Errorf("%w: invalid machine id", ErrInvalidPolicy)
		}
	}
	if err := validateTracks(st.Tracks); err != nil {
		return policyState{}, err
	}
	if len(st.AllowedOrigins) > maxPolicyOriginEntries {
		return policyState{}, fmt.Errorf("%w: too many allowed origin patterns", ErrInvalidPolicy)
	}
	seen := make(map[string]bool, len(st.AllowedOrigins))
	origins := make([]string, 0, len(st.AllowedOrigins))
	for _, raw := range st.AllowedOrigins {
		canonical, err := permissionmodel.ParseOriginPattern(raw)
		if err != nil {
			return policyState{}, fmt.Errorf("%w: invalid allowed origin pattern", ErrInvalidPolicy)
		}
		if !seen[canonical] {
			seen[canonical] = true
			origins = append(origins, canonical)
		}
	}
	slices.Sort(origins)
	next := clonePolicyState(st)
	if len(origins) == 0 {
		next.AllowedOrigins = nil
	} else {
		next.AllowedOrigins = origins
	}
	if _, err := resolvePolicy(next); err != nil {
		return policyState{}, fmt.Errorf("%w: %v", ErrInvalidPolicy, err)
	}
	return next, nil
}

func buildPolicyView(st policyState) (policyView, error) {
	policy, err := resolvePolicy(st)
	if err != nil {
		return policyView{}, err
	}
	machines := cloneMachines(st.Machines)
	if machines == nil {
		machines = map[string]bool{}
	}
	origins := slices.Clone(st.AllowedOrigins)
	if origins == nil {
		origins = []string{}
	}
	effective := make(map[string]bool, len(st.Machines))
	for id, on := range st.Machines {
		effective[id] = st.Enabled && on
	}
	return policyView{
		Enabled:        st.Enabled,
		Machines:       machines,
		Preset:         st.Preset,
		Tracks:         st.Tracks.clone(),
		AllowedOrigins: origins,
		RevocationGen:  st.RevocationGen,
		EffectivePolicy: effectivePolicyView{
			Preset: permissionmodel.MatchingPreset(policy),
			Policy: policy,
		},
		EffectiveMachines: effective,
	}, nil
}

// PolicyStore owns the atomic 0600 owner policy file and the in-flight call cancellation fence.
type PolicyStore struct {
	mu         sync.Mutex
	dir        string
	loaded     bool
	loadErr    error
	state      policyState
	flights    map[uint64]context.CancelFunc
	nextFlight uint64
	persist    func(policyState) error
}

var sharedPolicyStores sync.Map

// SharedPolicyStore returns the process-wide policy store for a stable manager data directory.
func SharedPolicyStore(dir string) *PolicyStore {
	key := filepath.Clean(dir)
	if s, ok := sharedPolicyStores.Load(key); ok {
		return s.(*PolicyStore)
	}
	s := NewPolicyStore(key)
	actual, _ := sharedPolicyStores.LoadOrStore(key, s)
	return actual.(*PolicyStore)
}

// NewPolicyStore builds a policy store rooted at dir.
func NewPolicyStore(dir string) *PolicyStore {
	return &PolicyStore{dir: filepath.Clean(dir), flights: map[uint64]context.CancelFunc{}}
}

func (s *PolicyStore) path() string {
	if s.dir == "" || s.dir == "." {
		return ""
	}
	return filepath.Join(s.dir, policyFileName)
}

func (s *PolicyStore) ensureLoadedLocked() error {
	if s.loaded {
		return s.loadErr
	}
	s.loaded = true
	s.state = defaultPolicyState()
	path := s.path()
	if path == "" {
		return nil
	}
	linfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		s.loadErr = err
		return err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		s.loadErr = errors.New("agent browser policy must not be a symbolic link or non-regular file")
		return s.loadErr
	}
	f, err := openPolicyFile(path)
	if err != nil {
		s.loadErr = err
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) {
		s.loadErr = errors.New("agent browser policy file changed while opening")
		return s.loadErr
	}
	if info.Size() > maxPolicyBytes {
		s.loadErr = errors.New("agent browser policy is not a regular policy file within size limits")
		return s.loadErr
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPolicyBytes+1))
	if err != nil || len(data) > maxPolicyBytes {
		s.loadErr = errors.New("agent browser policy is unreadable")
		return s.loadErr
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var st policyState
	if err := dec.Decode(&st); err != nil {
		s.loadErr = fmt.Errorf("agent browser policy: %w", err)
		return s.loadErr
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		s.loadErr = errors.New("agent browser policy has trailing data")
		return s.loadErr
	}
	normalized, err := normalizePolicyState(st)
	if err != nil {
		s.loadErr = err
		return err
	}
	s.state = normalized
	return nil
}

func (s *PolicyStore) persistLocked(st policyState) error {
	path := s.path()
	if path == "" {
		return errors.New("agent browser policy directory is unavailable")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if len(raw)+1 > maxPolicyWriteBytes {
		return errors.New("agent browser policy is too large")
	}
	tmp, err := os.CreateTemp(s.dir, ".agent-browser-policy-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (s *PolicyStore) writeStateLocked(st policyState) error {
	if s.persist != nil {
		return s.persist(st)
	}
	return s.persistLocked(st)
}

func (s *PolicyStore) view() (policyView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return policyView{}, err
	}
	return buildPolicyView(s.state)
}

func (s *PolicyStore) snapshot() (policyState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return policyState{}, err
	}
	return clonePolicyState(s.state), nil
}

func (s *PolicyStore) update(patch policyPatch) (policyView, policyChanges, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return policyView{}, policyChanges{}, err
	}
	prev := clonePolicyState(s.state)
	next := clonePolicyState(s.state)
	if patch.Enabled != nil {
		next.Enabled = *patch.Enabled
	}
	if patch.Machines != nil {
		next.Machines = cloneMachines(patch.Machines)
	}
	if patch.Preset != nil {
		next.Preset = permissionmodel.PresetName(*patch.Preset)
	}
	if patch.Tracks != nil {
		next.Tracks = patch.Tracks.clone()
	}
	if patch.AllowedOrigins != nil {
		next.AllowedOrigins = slices.Clone(*patch.AllowedOrigins)
	}
	normalized, err := normalizePolicyState(next)
	if err != nil {
		return policyView{}, policyChanges{}, err
	}
	changes := policyChanges{}
	disablingAll := !normalized.Enabled && (prev.Enabled || (patch.Enabled != nil && !*patch.Enabled))
	if disablingAll {
		changes.disabledAll = true
	}
	if changes.disabledAll {
		for id, was := range prev.Machines {
			if was {
				changes.disabledMachines = append(changes.disabledMachines, id)
			}
		}
	} else {
		for id, was := range prev.Machines {
			if was && !normalized.Machines[id] {
				changes.disabledMachines = append(changes.disabledMachines, id)
			}
		}
	}
	slices.Sort(changes.disabledMachines)
	persistErr := s.writeStateLocked(normalized)
	if persistErr == nil {
		s.state = normalized
		view, err := buildPolicyView(normalized)
		if err != nil {
			return policyView{}, policyChanges{}, err
		}
		if changes.disabledAll || len(changes.disabledMachines) > 0 {
			changes.cancelled = s.cancelFlightsLocked()
		}
		return view, changes, nil
	}
	wrapErr := fmt.Errorf("%w: %v", errPolicyPersist, persistErr)
	if disablingAll {
		safe := clonePolicyState(prev)
		safe.Enabled = false
		if safe.RevocationGen != ^uint64(0) {
			safe.RevocationGen++
		}
		s.state = safe
		changes.cancelled = s.cancelFlightsLocked()
		view, viewErr := buildPolicyView(s.state)
		if viewErr != nil {
			return policyView{}, changes, wrapErr
		}
		return view, changes, wrapErr
	}
	if len(changes.disabledMachines) > 0 {
		safe := clonePolicyState(prev)
		if safe.Machines == nil {
			safe.Machines = map[string]bool{}
		}
		for _, id := range changes.disabledMachines {
			safe.Machines[id] = false
		}
		s.state = safe
		changes.cancelled = s.cancelFlightsLocked()
		view, viewErr := buildPolicyView(s.state)
		if viewErr != nil {
			return policyView{}, changes, wrapErr
		}
		return view, changes, wrapErr
	}
	// Enabling or neutral updates never write in-memory enabled state when persistence fails.
	view, viewErr := buildPolicyView(s.state)
	if viewErr != nil {
		return policyView{}, policyChanges{}, wrapErr
	}
	return view, policyChanges{}, wrapErr
}

func (s *PolicyStore) killSwitch() (policyView, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return policyView{}, 0, err
	}
	next := clonePolicyState(s.state)
	next.Enabled = false
	if next.RevocationGen == ^uint64(0) {
		s.state = next
		cancelled := s.cancelFlightsLocked()
		view, err := buildPolicyView(s.state)
		if err != nil {
			return policyView{}, cancelled, err
		}
		return view, cancelled, errPolicyKillSwitchExhausted
	}
	next.RevocationGen++
	normalized, err := normalizePolicyState(next)
	if err != nil {
		return policyView{}, 0, err
	}
	// Fail closed in memory before persistence so a disk error never leaves policy active.
	s.state = normalized
	cancelled := s.cancelFlightsLocked()
	view, err := buildPolicyView(normalized)
	if err != nil {
		return policyView{}, cancelled, err
	}
	if persistErr := s.writeStateLocked(normalized); persistErr != nil {
		return view, cancelled, fmt.Errorf("%w: %v", errPolicyPersist, persistErr)
	}
	return view, cancelled, nil
}

func (s *PolicyStore) beginFlight(ctx context.Context) (context.Context, func(), bool) {
	if s == nil {
		return ctx, func() {}, true
	}
	s.mu.Lock()
	if err := s.ensureLoadedLocked(); err != nil || !s.state.Enabled {
		s.mu.Unlock()
		return ctx, func() {}, false
	}
	s.nextFlight++
	id := s.nextFlight
	if s.flights == nil {
		s.flights = map[uint64]context.CancelFunc{}
	}
	cctx, cancel := context.WithCancel(ctx)
	s.flights[id] = cancel
	s.mu.Unlock()
	return cctx, func() {
		cancel()
		s.mu.Lock()
		delete(s.flights, id)
		s.mu.Unlock()
	}, true
}

func (s *PolicyStore) cancelFlightsLocked() int {
	n := len(s.flights)
	for _, cancel := range s.flights {
		cancel()
	}
	return n
}

func (s *PolicyStore) machineEnabled(machineID string) (bool, error) {
	st, err := s.snapshot()
	if err != nil {
		return false, err
	}
	if !st.Enabled {
		return false, nil
	}
	return st.Machines[machineID], nil
}

func (s *PolicyStore) originsAllowed(sites []string) error {
	st, err := s.snapshot()
	if err != nil {
		return errors.New("agent browser policy is unavailable")
	}
	if len(st.AllowedOrigins) == 0 {
		return errors.New("agent browser policy has no allowed origins")
	}
	for _, site := range sites {
		if !permissionmodel.OriginAllowed(site, st.AllowedOrigins) {
			return errors.New("agent browser site is outside the policy allowed origins")
		}
	}
	return nil
}

type policyDeps struct {
	dir        string
	logf       func(string, ...any)
	drain      func(ctx context.Context, reason string) proto.ToolResult
	machineOff func(ctx context.Context, machineID string)
}

type policyCaller struct {
	Role      string
	DeviceID  string
	Extension string
	Paired    bool
}

func (c policyCaller) owner() bool {
	return c.Role == "full" && !c.Paired && c.Extension == ""
}

func readPolicyCaller(r *http.Request) (policyCaller, bool) {
	roles := r.Header.Values(extwire.HeaderRole)
	exts := r.Header.Values(extwire.HeaderExtension)
	if len(roles) != 1 || len(exts) > 1 {
		return policyCaller{}, false
	}
	role := roles[0]
	if role == "" || strings.ContainsAny(role, " ,\t") {
		return policyCaller{}, false
	}
	ext := ""
	if len(exts) == 1 {
		ext = exts[0]
	}
	if ext != "" && role != "extension" {
		return policyCaller{}, false
	}
	return policyCaller{
		Role: role, DeviceID: r.Header.Get(extwire.HeaderDevice), Extension: ext,
		Paired: r.Header.Get(extwire.HeaderPaired) == "1",
	}, true
}

type policyAudit struct {
	Action           string  `json:"action"`
	Operation        string  `json:"operation,omitempty"`
	CredentialDomain string  `json:"credential_domain,omitempty"`
	Outcome          string  `json:"outcome"`
	ReasonCode       string  `json:"reason_code,omitempty"`
	RequiresAudit    bool    `json:"requires_audit,omitempty"`
	CallerRole       string  `json:"caller_role,omitempty"`
	CallerDevice     string  `json:"caller_device,omitempty"`
	CallerExtension  string  `json:"caller_extension,omitempty"`
	RevocationGen    *uint64 `json:"revocation_gen,omitempty"`
	Cancelled        int     `json:"cancelled"`
	Closed           int     `json:"closed"`
	Failed           int     `json:"failed"`
	PersistFailed    bool    `json:"persist_failed,omitempty"`
	DurationMS       int64   `json:"duration_ms,omitempty"`
}

func emitPolicyAudit(logf func(string, ...any), rec policyAudit) {
	if logf == nil {
		return
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return
	}
	logf("agent-browser audit %s", raw)
}

func mutationTrigger(c policyCaller, ok bool) permissionmodel.TriggerContext {
	if ok && c.owner() {
		return permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect, Provenance: permissionmodel.ProvenanceOwner}
	}
	return permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted, Provenance: permissionmodel.ProvenanceUntrustedExternal}
}

func emitPolicyMutation(logf func(string, ...any), c policyCaller, ok bool, allowed bool, reason string, gen *uint64) {
	rec := policyAudit{
		Action:           permissionmodel.AgentBrowserActionPolicyChange,
		Operation:        "policy_settings_mutation",
		CredentialDomain: "policy_settings_mutation",
		RequiresAudit:    true,
		CallerRole:       c.Role,
		CallerDevice:     c.DeviceID,
		CallerExtension:  c.Extension,
		RevocationGen:    gen,
	}
	if allowed {
		rec.Outcome = string(permissionmodel.OutcomeAllowAudit)
		if reason == "" {
			reason = string(permissionmodel.ReasonAllowOwnerDirect)
		}
		rec.ReasonCode = reason
	} else {
		res := permissionmodel.EvaluateAgentBrowser(permissionmodel.EvalRequest{
			Trigger: mutationTrigger(c, ok),
			Action:  permissionmodel.AgentBrowserActionPolicyChange,
		}, permissionmodel.DefaultPolicy(), registry())
		rec.Outcome = string(res.Outcome)
		rec.ReasonCode = string(res.ReasonCode)
		rec.RequiresAudit = true
	}
	emitPolicyAudit(logf, rec)
}

type policyHandler struct {
	store *PolicyStore
	deps  policyDeps
}

// RegisterPolicyRoutes mounts the owner-direct standalone agent browser policy routes.
func RegisterPolicyRoutes(api *http.ServeMux, dir string, logf func(string, ...any), drain func(context.Context, string) proto.ToolResult, machineOff func(context.Context, string)) {
	h := &policyHandler{store: SharedPolicyStore(dir), deps: policyDeps{dir: dir, logf: logf, drain: drain, machineOff: machineOff}}
	api.HandleFunc("GET /api/v1/settings/agent-browser", h.settings)
	api.HandleFunc("PUT /api/v1/settings/agent-browser", h.settings)
	api.HandleFunc("POST /api/v1/settings/agent-browser/kill-switch", h.killSwitch)
}

func (h *policyHandler) settings(w http.ResponseWriter, r *http.Request) {
	caller, ok := readPolicyCaller(r)
	if !ok || !caller.owner() {
		if r.Method == http.MethodPut {
			emitPolicyMutation(h.deps.logf, caller, ok, false, "", nil)
		}
		writePolicyErr(w, http.StatusForbidden, errors.New("agent browser policy is only available to the owner"))
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		view, err := h.store.view()
		if err != nil {
			writePolicyErr(w, http.StatusInternalServerError, errors.New("agent browser policy is unavailable"))
			return
		}
		writePolicyJSON(w, view)
		return
	}
	if r.Method != http.MethodPut {
		writePolicyErr(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
		return
	}
	var patch policyPatch
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPolicyWriteBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&patch); err != nil {
		emitPolicyMutation(h.deps.logf, caller, ok, false, "", nil)
		writePolicyErr(w, http.StatusBadRequest, errors.New("invalid agent browser policy request"))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		emitPolicyMutation(h.deps.logf, caller, ok, false, "", nil)
		writePolicyErr(w, http.StatusBadRequest, errors.New("invalid agent browser policy request"))
		return
	}
	view, changes, err := h.store.update(patch)
	if err != nil {
		if errors.Is(err, errPolicyPersist) {
			closed, failed := 0, 0
			if changes.disabledAll || len(changes.disabledMachines) > 0 {
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
				if changes.disabledAll {
					closed, failed, _ = h.drain(cleanupCtx, RevokeReasonGateOff)
				}
				for _, id := range changes.disabledMachines {
					if h.deps.machineOff != nil {
						h.deps.machineOff(cleanupCtx, id)
					}
				}
				cancel()
			}
			gen := view.RevocationGen
			emitPolicyAudit(h.deps.logf, policyAudit{
				Action: permissionmodel.AgentBrowserActionPolicyChange, Operation: "policy_settings_mutation",
				CredentialDomain: "policy_settings_mutation", Outcome: string(permissionmodel.OutcomeDeny),
				ReasonCode: "policy_persist_failed", RequiresAudit: true, CallerRole: caller.Role,
				CallerDevice: caller.DeviceID, CallerExtension: caller.Extension, RevocationGen: &gen,
				Cancelled: changes.cancelled, Closed: closed, Failed: failed, PersistFailed: true,
			})
			writePolicyErr(w, http.StatusInternalServerError, errPolicyPersist)
			return
		}
		status := http.StatusInternalServerError
		if errors.Is(err, ErrInvalidPolicy) {
			status = http.StatusBadRequest
		}
		emitPolicyMutation(h.deps.logf, caller, ok, false, "", nil)
		writePolicyErr(w, status, err)
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	if changes.disabledAll {
		h.drain(cleanupCtx, RevokeReasonGateOff)
	}
	for _, id := range changes.disabledMachines {
		if h.deps.machineOff != nil {
			h.deps.machineOff(cleanupCtx, id)
		}
	}
	gen := view.RevocationGen
	emitPolicyMutation(h.deps.logf, caller, ok, true, "", &gen)
	writePolicyJSON(w, view)
}

type killSwitchResponse struct {
	policyView
	Closed    int `json:"closed"`
	Failed    int `json:"failed"`
	Cancelled int `json:"cancelled"`
}

func (h *policyHandler) drain(ctx context.Context, reason string) (int, int, bool) {
	if h.deps.drain == nil {
		return 0, 0, false
	}
	res := h.deps.drain(ctx, reason)
	var summary struct {
		Closed int `json:"closed"`
		Failed int `json:"failed"`
	}
	parsed := false
	if len(res.Content) > 0 {
		if err := json.Unmarshal([]byte(res.Content[0].Text), &summary); err == nil {
			parsed = true
		}
	}
	if res.IsError {
		if !parsed || summary.Failed == 0 {
			summary.Failed = 1
		}
		return summary.Closed, summary.Failed, true
	}
	if !parsed {
		return 0, 0, false
	}
	return summary.Closed, summary.Failed, false
}

func (h *policyHandler) killSwitch(w http.ResponseWriter, r *http.Request) {
	caller, ok := readPolicyCaller(r)
	if !ok || !caller.owner() {
		emitPolicyMutation(h.deps.logf, caller, ok, false, "", nil)
		writePolicyErr(w, http.StatusForbidden, errors.New("agent browser policy is only available to the owner"))
		return
	}
	if r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		var body map[string]json.RawMessage
		err := dec.Decode(&body)
		if err != nil && !errors.Is(err, io.EOF) {
			emitPolicyMutation(h.deps.logf, caller, ok, false, "", nil)
			writePolicyErr(w, http.StatusBadRequest, errors.New("invalid agent browser kill switch request"))
			return
		}
		if err == nil {
			if err := dec.Decode(&struct{}{}); err != io.EOF {
				emitPolicyMutation(h.deps.logf, caller, ok, false, "", nil)
				writePolicyErr(w, http.StatusBadRequest, errors.New("invalid agent browser kill switch request"))
				return
			}
		}
	}
	start := time.Now()
	view, cancelled, err := h.store.killSwitch()
	persistFailed := errors.Is(err, errPolicyPersist)
	applied := persistFailed || errors.Is(err, errPolicyKillSwitchExhausted)
	if err != nil && !applied {
		emitPolicyAudit(h.deps.logf, policyAudit{
			Action: "agent.browser.kill_switch", Operation: RevokeReasonKillSwitch, Outcome: string(permissionmodel.OutcomeDeny),
			ReasonCode: "deny_policy_kill_switch_failed", RequiresAudit: true, CallerRole: caller.Role,
			CallerDevice: caller.DeviceID, DurationMS: time.Since(start).Milliseconds(),
		})
		writePolicyErr(w, http.StatusInternalServerError, errors.New("agent browser kill switch failed"))
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	closed, failed, _ := h.drain(cleanupCtx, RevokeReasonKillSwitch)
	ids := make([]string, 0, len(view.Machines))
	for id, on := range view.Machines {
		if on {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		if h.deps.machineOff != nil {
			h.deps.machineOff(cleanupCtx, id)
		}
	}
	cancel()
	gen := view.RevocationGen
	if persistFailed {
		emitPolicyAudit(h.deps.logf, policyAudit{
			Action: "agent.browser.kill_switch", Operation: RevokeReasonKillSwitch,
			Outcome: string(permissionmodel.OutcomeDeny), ReasonCode: "policy_persist_failed",
			RequiresAudit: true, CallerRole: caller.Role, CallerDevice: caller.DeviceID,
			RevocationGen: &gen, Cancelled: cancelled, Closed: closed, Failed: failed,
			PersistFailed: true, DurationMS: time.Since(start).Milliseconds(),
		})
		writePolicyErr(w, http.StatusInternalServerError, errPolicyPersist)
		return
	}
	if err != nil {
		emitPolicyAudit(h.deps.logf, policyAudit{
			Action: "agent.browser.kill_switch", Operation: RevokeReasonKillSwitch,
			Outcome: string(permissionmodel.OutcomeDeny), ReasonCode: "deny_policy_kill_switch_failed",
			RequiresAudit: true, CallerRole: caller.Role, CallerDevice: caller.DeviceID,
			RevocationGen: &gen, Cancelled: cancelled, Closed: closed, Failed: failed,
			DurationMS: time.Since(start).Milliseconds(),
		})
		writePolicyErr(w, http.StatusInternalServerError, errors.New("agent browser kill switch failed"))
		return
	}
	emitPolicyAudit(h.deps.logf, policyAudit{
		Action: "agent.browser.kill_switch", Operation: RevokeReasonKillSwitch,
		Outcome: string(permissionmodel.OutcomeAllow), ReasonCode: RevokeReasonKillSwitch,
		RequiresAudit: true, CallerRole: caller.Role, CallerDevice: caller.DeviceID,
		RevocationGen: &gen, Cancelled: cancelled, Closed: closed, Failed: failed,
		DurationMS: time.Since(start).Milliseconds(),
	})
	writePolicyJSON(w, killSwitchResponse{policyView: view, Closed: closed, Failed: failed, Cancelled: cancelled})
}

func writePolicyJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func writePolicyErr(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
}
