package models

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	nativeAuthSignedOutTTL = 60 * time.Second
	nativeAuthSignedInTTL  = 5 * time.Minute
	nativeAuthUnknownTTL   = 5 * time.Minute
)

var (
	nativeAuthWait       = 1500 * time.Millisecond
	nativeAuthRPCTimeout = 5 * time.Second
)

type nativeAuthKey struct {
	machine   string
	launcher  string
	purpose   string
	configDir string
}

type nativeAuthEntry struct {
	state string // "" (unknown/fail-open) | "logged_in" | assistantwire.LauncherAuthNotLoggedIn
	at    time.Time
}

type nativeAuthBook struct {
	mu       sync.Mutex
	entries  map[nativeAuthKey]nativeAuthEntry
	inFlight map[nativeAuthKey]chan struct{}
}

func (b *nativeAuthBook) getFresh(key nativeAuthKey, now time.Time) (nativeAuthEntry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[key]
	if !ok {
		return nativeAuthEntry{}, false
	}
	ttl := nativeAuthUnknownTTL
	switch e.state {
	case assistantwire.LauncherAuthNotLoggedIn:
		ttl = nativeAuthSignedOutTTL
	case "logged_in":
		ttl = nativeAuthSignedInTTL
	}
	if now.Sub(e.at) >= ttl {
		return nativeAuthEntry{}, false
	}
	return e, true
}

func (b *nativeAuthBook) put(key nativeAuthKey, state string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[nativeAuthKey]nativeAuthEntry{}
	}
	b.entries[key] = nativeAuthEntry{state: state, at: now}
}

func isAssistantAuthPurpose(purpose string) bool {
	switch purpose {
	case "assistant", PurposeSupervise, "task", PurposeAgent:
		return true
	default:
		return false
	}
}

func (c *Component) nativeAuthKeyFor(ctx context.Context, machine, launcher, purpose string) nativeAuthKey {
	id := cmp.Or(c.host.Canonical(machine), strings.TrimSpace(machine))
	normPurpose := ""
	configDir := ""
	if isAssistantAuthPurpose(purpose) {
		normPurpose = "assistant"
		if b, err := c.ResolveModel(ctx, "assistant"); err == nil {
			configDir = strings.TrimSpace(b.ConfigDir)
		}
	}
	return nativeAuthKey{machine: id, launcher: launcher, purpose: normPurpose, configDir: configDir}
}

func (c *Component) isNativeClaudeCandidate(ctx context.Context, machine string, l assistantwire.ConfiguredLauncher) bool {
	if l.Name != "claude" || strings.TrimSpace(l.BaseURL) != "" {
		return false
	}
	if proto.CanonicalLauncherSource(l.Source) == "persona" || proto.IsExternalLauncher(l.Name) {
		return false
	}
	target := c.ResolveHealthTarget(ctx, machine, l.Name)
	return target.channelKind == proto.ChannelNative
}

// NativeLauncherAuthStatus returns assistantwire.LauncherAuthNotLoggedIn when native claude on machine d is explicitly
// reported as signed out for purpose, or "" when signed in, not applicable, or unknown (fail-open for older nodes).
func (c *Component) NativeLauncherAuthStatus(ctx context.Context, d assistantwire.Device, l assistantwire.ConfiguredLauncher, purpose string) string {
	if !c.isNativeClaudeCandidate(ctx, d.ID, l) {
		return ""
	}
	now := time.Now()
	if r, ok := c.LauncherHealth(ctx, d.ID, l.Name); ok && r.SignedOut(now) {
		return assistantwire.LauncherAuthNotLoggedIn
	}
	key := c.nativeAuthKeyFor(ctx, d.ID, l.Name, purpose)
	if e, ok := c.nativeAuth.getFresh(key, now); ok {
		if e.state == assistantwire.LauncherAuthNotLoggedIn {
			return assistantwire.LauncherAuthNotLoggedIn
		}
		return ""
	}
	if !d.Online || !d.Reachable || d.ExternalInventory {
		return ""
	}

	b := &c.nativeAuth
	b.mu.Lock()
	ch := b.inFlight[key]
	if ch == nil {
		ch = make(chan struct{})
		if b.inFlight == nil {
			b.inFlight = map[nativeAuthKey]chan struct{}{}
		}
		b.inFlight[key] = ch
		go c.runNativeClaudeAuthProbe(d.ID, key, ch)
	}
	b.mu.Unlock()

	timer := time.NewTimer(nativeAuthWait)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		return ""
	case <-ctx.Done():
		return ""
	}
	if e, ok := b.getFresh(key, time.Now()); ok && e.state == assistantwire.LauncherAuthNotLoggedIn {
		return assistantwire.LauncherAuthNotLoggedIn
	}
	return ""
}

func (c *Component) runNativeClaudeAuthProbe(machine string, key nativeAuthKey, done chan struct{}) {
	defer func() {
		c.nativeAuth.mu.Lock()
		delete(c.nativeAuth.inFlight, key)
		c.nativeAuth.mu.Unlock()
		close(done)
	}()
	rpcCtx, cancel := context.WithTimeout(context.Background(), nativeAuthRPCTimeout)
	defer cancel()
	params := map[string]any{"name": key.launcher}
	if key.purpose != "" {
		params["purpose"] = key.purpose
	}
	if key.configDir != "" {
		params["config_dir"] = key.configDir
	}
	var st proto.ClaudeAuthStatus
	err := c.host.Call(rpcCtx, machine, assistantwire.DeviceClaudeAuthStatus, params, &st)
	now := time.Now()
	if err != nil {
		c.nativeAuth.put(key, "", now)
		return
	}
	switch st.State {
	case proto.ClaudeNotLoggedIn:
		c.nativeAuth.put(key, assistantwire.LauncherAuthNotLoggedIn, now)
		if key.purpose == "" {
			c.RecordHealth(rpcCtx, machine, key.launcher, HealthResult{
				Ok: false, NotLoggedIn: true, Agent: "claude", Err: "not logged in", Source: HealthSourceCheck,
			})
		}
	case proto.ClaudeLoggedIn:
		c.nativeAuth.put(key, "logged_in", now)
		if key.purpose == "" {
			if r, ok := c.LauncherHealth(rpcCtx, machine, key.launcher); ok && r.State == HealthNotLoggedIn {
				c.RecordHealth(rpcCtx, machine, key.launcher, HealthResult{
					Ok: true, Agent: "claude", Source: HealthSourceCheck,
				})
			}
		}
	default:
		c.nativeAuth.put(key, "", now)
	}
}

// NoteAssistantSignInRefusal records a structured signed-out refusal from an assistant or space conversation start so
// subsequent picker reads disable that native launcher without affecting managed/gateway channels or unrelated start tests.
func (c *Component) NoteAssistantSignInRefusal(ctx context.Context, machine, launcher string, err error) {
	if err == nil || strings.TrimSpace(machine) == "" {
		return
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return
	}
	launcher = cmp.Or(strings.TrimSpace(launcher), "claude")
	if proto.IsExternalLauncher(launcher) {
		return
	}
	target := c.ResolveHealthTarget(ctx, machine, launcher)
	if target.channelKind != proto.ChannelNative {
		return
	}
	switch re.Code {
	case proto.TurnErrorNotLoggedIn:
		if launcher == "claude" {
			key := c.nativeAuthKeyFor(ctx, machine, launcher, "assistant")
			c.nativeAuth.put(key, assistantwire.LauncherAuthNotLoggedIn, time.Now())
		}
	case proto.CodeClaudeNotLoggedIn, proto.CodeCodexNotLoggedIn, proto.CodeAgyNotLoggedIn:
		c.RecordHealth(ctx, machine, launcher, HealthResult{
			Ok: false, NotLoggedIn: true, Agent: target.runtime, Err: re.Message, Source: HealthSourceStart,
		})
	}
}

// RefreshNativeAuthForPicker checks native launchers in list for machine d under purpose and returns the set of
// launcher names explicitly found signed out.
func (c *Component) RefreshNativeAuthForPicker(ctx context.Context, d assistantwire.Device, purpose string, list []assistantwire.ConfiguredLauncher) map[string]bool {
	var signedOut map[string]bool
	for _, l := range list {
		if c.NativeLauncherAuthStatus(ctx, d, l, purpose) == assistantwire.LauncherAuthNotLoggedIn {
			if signedOut == nil {
				signedOut = map[string]bool{}
			}
			signedOut[l.Name] = true
		}
	}
	return signedOut
}

// WithHealthForPurpose combines WithHealth with purpose-scoped native sign-in status probing so unauthenticated native
// launchers are separated into left (with structured auth_status: "not_logged_in") even before a failing start or when
// periodic launcher health scans are off.
func (c *Component) WithHealthForPurpose(ctx context.Context, d assistantwire.Device, purpose string, list []assistantwire.ConfiguredLauncher, keep string) (shown []LauncherWithHealth, left []UnhealthyLauncher) {
	signedOut := c.RefreshNativeAuthForPicker(ctx, d, purpose, list)
	shown, left = c.WithHealth(ctx, d.ID, list, keep)
	now := time.Now().UTC()
	filtered := shown[:0]
	for _, item := range shown {
		if signedOut[item.Name] {
			left = append(left, UnhealthyLauncher{
				ConfiguredLauncher: item.ConfiguredLauncher,
				Record: LauncherHealth{
					Machine:     d.ID,
					Launcher:    item.Name,
					Channel:     proto.NativeChannel(item.Name),
					ChannelKind: proto.ChannelNative,
					Agent:       cmp.Or(item.AgentType, item.Agent, "claude"),
					State:       HealthNotLoggedIn,
					Kind:        ErrKindNotLoggedIn,
					CheckedAt:   now,
					SignedOutAt: now,
				},
			})
			continue
		}
		if item.Health != nil && item.Health.State == HealthNotLoggedIn {
			item.AuthStatus = assistantwire.LauncherAuthNotLoggedIn
		}
		filtered = append(filtered, item)
	}
	return filtered, left
}

// MachineHealthSummary partitions a machine's recorded launcher health into active faults (failing_launchers) and
// explicitly signed-out native launchers (not_logged_in_launchers).
func (c *Component) MachineHealthSummary(ctx context.Context, machine string) (failed []LauncherHealth, failingNames []string, notLoggedInNames []string, loaded bool) {
	recs := c.HealthRecords(ctx, "", machine)
	if !c.HealthLoaded() {
		return nil, nil, nil, false
	}
	now := time.Now()
	failed = make([]LauncherHealth, 0)
	failingNames = make([]string, 0)
	for _, r := range recs {
		name := strings.TrimSpace(r.Launcher)
		if r.Failing() {
			failed = append(failed, r)
			if name != "" && !slices.Contains(failingNames, name) {
				failingNames = append(failingNames, name)
			}
			continue
		}
		if r.State == HealthNotLoggedIn && r.SignedOut(now) && name != "" && !slices.Contains(notLoggedInNames, name) {
			notLoggedInNames = append(notLoggedInNames, name)
		}
	}
	slices.Sort(failingNames)
	slices.Sort(notLoggedInNames)
	return failed, failingNames, notLoggedInNames, true
}
