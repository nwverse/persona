package extmgr

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/egress"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	memoryEnginesMost      = 16
	memoryEngineBytesMost  = 128 << 10
	memoryEngineTimeoutMax = 5000
)

// memoryEngineConfig is owner-managed manager.json policy. A nil config
// keeps implicit v1 discovery. A configured plan is an explicit allowlist
// in priority order, with at most one designated writer.
type memoryEngineConfig struct {
	Primary      *memoryEngineBinding  `json:"primary,omitempty"`
	Supplemental []memoryEngineBinding `json:"supplemental,omitempty"`
	MaxBytes     int                   `json:"max_bytes"`
}

type memoryInstallation struct {
	InstalledAt      time.Time `json:"installed_at"`
	PermissionDigest string    `json:"permissions_digest"`
}

type memoryEngineBinding struct {
	ConfirmCleanPurge string `json:"confirm_clean_purge,omitempty"`
	Extension         string `json:"extension"`
	Contribution      string `json:"contribution"`
	Dataset           string `json:"dataset"`
	memoryInstallation
	Spaces          []string `json:"spaces"` // The empty string explicitly grants the main space.
	ShareQuery      bool     `json:"share_query,omitempty"`
	AllowRemote     bool     `json:"allow_remote,omitempty"`
	AllowLegacyPool bool     `json:"allow_legacy_pool,omitempty"`
	// Write records the owner's choice for a dataset. Retain additionally
	// requires the explicit owner namespace and permitted visibility.
	Write           bool     `json:"write,omitempty"`
	OwnerID         string   `json:"owner_id,omitempty"`
	WriteVisibility []string `json:"write_visibility,omitempty"`
	MaxBytes        int      `json:"max_bytes"`
	TimeoutMS       int      `json:"timeout_ms"`
}

var memoryEngineToken = lazyre.New(`^[a-z0-9][a-z0-9._-]{0,127}$`)

func (c *memoryEngineConfig) bindings() []memoryEngineBinding {
	if c.Primary == nil {
		return c.Supplemental
	}
	return append([]memoryEngineBinding{*c.Primary}, c.Supplemental...)
}

func (c *memoryEngineConfig) validate() error {
	if c == nil {
		return nil
	}
	bindings := c.bindings()
	if len(bindings) > memoryEnginesMost || c.MaxBytes < 1 || c.MaxBytes > memoryEngineBytesMost {
		return errors.New("invalid memory engine count or total byte budget")
	}
	seen := make(map[memorySourceKey]bool, len(bindings))
	for i, b := range bindings {
		key := memorySourceKey{extension: b.Extension, contribution: b.Contribution}
		if seen[key] || !extensionIDPattern.MatchString(b.Extension) || !memoryEngineToken.MatchString(b.Contribution) ||
			!memoryEngineToken.MatchString(b.Dataset) || b.InstalledAt.IsZero() || b.PermissionDigest == "" {
			return fmt.Errorf("memory engine %d requires a unique contribution and a pinned installation, grant and dataset", i+1)
		}
		if b.Write && (i != 0 || c.Primary == nil) {
			return fmt.Errorf("memory engine %d: only the primary may be the dataset writer", i+1)
		}
		if b.OwnerID != "" && !memoryEngineToken.MatchString(b.OwnerID) {
			return fmt.Errorf("memory engine %d: invalid owner namespace", i+1)
		}
		for _, visibility := range b.WriteVisibility {
			if ext.NormalizeMemoryVisibility(visibility) == "" {
				return fmt.Errorf("memory engine %d: invalid write visibility", i+1)
			}
		}
		if b.MaxBytes < 1 || b.MaxBytes > c.MaxBytes || b.TimeoutMS < 1 || b.TimeoutMS > memoryEngineTimeoutMax {
			return fmt.Errorf("memory engine %d: invalid byte budget or timeout", i+1)
		}
		for _, space := range b.Spaces {
			if space != "" && !memoryEngineToken.MatchString(space) {
				return fmt.Errorf("memory engine %d: invalid space", i+1)
			}
		}
		seen[key] = true
	}
	return nil
}

func mainSpace(space string) string {
	if space == "main" {
		return ""
	}
	return space
}

func (b memoryEngineBinding) allowsSpace(space string) bool {
	return slices.ContainsFunc(b.Spaces, func(s string) bool { return mainSpace(s) == mainSpace(space) })
}

func (b memoryEngineBinding) allowsWrite(visibility string) bool {
	return slices.ContainsFunc(b.WriteVisibility, func(v string) bool { return ext.NormalizeMemoryVisibility(v) == visibility })
}

func (b memoryEngineBinding) allows(p *extension.Extension, scene *memorySceneRead) bool {
	return b.matches(p) && scene != nil && b.allowsSpace(scene.Space)
}

func (b memoryEngineBinding) matches(p *extension.Extension) bool {
	return p != nil && p.Record.Enabled && p.Problem == "" && p.Record.InstalledAt.Equal(b.InstalledAt) &&
		p.Record.GrantedDigest == b.PermissionDigest && (p.Record.Remote == nil || b.AllowRemote)
}

func (t *memorySourcesTracker) engineConfig() *memoryEngineConfig {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.engines
}

// replaceEngines invalidates work and caches held under the previous grants.
// The supplied configuration is immutable once loaded.
func (t *memorySourcesTracker) replaceEngines(c *memoryEngineConfig) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, st := range t.entries {
		st.cancel()
	}
	clear(t.entries)
	t.engines = c
	t.targetedPending = false
	memorySourcesChanged()
}

type memoryEngineTarget struct {
	source  extension.MemorySource
	binding *memoryEngineBinding
}

// MemorySceneConfigured lets internal callers enable scoped recall even for
// scenes that used only the legacy pool by default.
func (h *Manager) MemorySceneConfigured() bool {
	if !h.startedNow() || h.extensions == nil {
		return false
	}
	return h.extensions.memory.engineConfig() != nil
}

func (h *Manager) LocalPrimaryMemory() bool {
	if !h.PrimaryMemoryConfigured() {
		return false
	}
	cfg := h.extensions.memory.engineConfig()
	if cfg == nil || cfg.Primary == nil {
		return false
	}
	p := h.extensions.reg.Snapshot(cfg.Primary.Extension)
	return cfg.Primary.matches(p) && localMemoryProvider(p)
}

// A local process can still send the query to a remote backend. Only
// skip the additional model screen for loopback-only installations.
func localMemoryProvider(p *extension.Extension) bool {
	if p == nil || p.Record.Remote != nil {
		return false
	}
	for _, host := range p.Record.Granted.Network {
		if c, ok := extension.ParseConfigNetwork(host); ok {
			if c.Malformed || c.List != "" {
				return false
			}
			target, err := extension.ConfiguredTarget(c, p.Record.Config)
			if err != "" {
				return false
			}
			host = target.Host
		}
		if !egress.IsLoopbackHost(host) {
			return false
		}
	}
	return true
}

// PrimaryMemoryConfigured reports whether the owner selected a primary memory
// engine. Query recall must not fall back to an unscoped legacy pool.
func (h *Manager) PrimaryMemoryConfigured() bool {
	if !h.startedNow() || h.extensions == nil {
		return false
	}
	cfg := h.extensions.memory.engineConfig()
	return cfg != nil && cfg.Primary != nil
}

func (ps *extensions) memoryEngineTargets(primaryOnly bool) (*memoryEngineConfig, []memoryEngineTarget) {
	cfg := ps.memory.engineConfig()
	if primaryOnly && (cfg == nil || cfg.Primary == nil) {
		return cfg, nil
	}
	sources := ps.reg.MemorySources()
	var targets []memoryEngineTarget
	if cfg == nil {
		for _, src := range sources {
			if src.On {
				targets = append(targets, memoryEngineTarget{source: src})
			}
		}
		return nil, targets
	}
	bindings := cfg.bindings()
	if primaryOnly {
		bindings = bindings[:1]
	}
	for _, binding := range bindings {
		for _, src := range sources {
			if src.On && src.Extension == binding.Extension && src.Contribution == binding.Contribution {
				targets = append(targets, memoryEngineTarget{source: src, binding: &binding})
				break
			}
		}
	}
	return cfg, targets
}

// bindMemoryFeedback fences the already admitted feedback method to the
// selected writer. A write grant cannot be shared with another installation.
func (ps *extensions) bindMemoryFeedback(ctx context.Context, cfg *memoryEngineConfig, target *memoryMethodTarget, events []wire.MemoryLedgerFeedbackEvent) (context.Context, context.CancelFunc, func() bool, error) {
	b := cfg.Primary
	p, epoch := ps.reg.SnapshotExactWithSettingsEpoch(target.extension)
	if b == nil || !b.Write || target.extension != b.Extension || target.contribution != b.Contribution ||
		!b.matches(p) || !memoryRuntimeEpoch(target.runtime, epoch) ||
		slices.ContainsFunc(events, func(e wire.MemoryLedgerFeedbackEvent) bool { return !b.allowsSpace(e.OriginSpace) }) {
		return nil, nil, nil, ErrMemoryProviderMissing
	}
	key := memorySourceKey{extension: target.extension, contribution: target.contribution}
	t := &ps.memory
	t.mu.Lock()
	if t.engines != cfg || !ps.memorySourceCurrent(key.extension, target.runtime, epoch, target.generation) {
		t.mu.Unlock()
		return nil, nil, nil, errMemorySourceChanged
	}
	lifetime := t.sourceState(key, target.runtime, target.generation, epoch).lifetime
	t.mu.Unlock()
	current := func() bool {
		return lifetime.Err() == nil && ps.memorySourceCurrent(key.extension, target.runtime, epoch, target.generation)
	}
	if target.runtime != nil && target.runtime.proc != nil && t.caller == nil {
		target.caller = memoryProcessCaller{proc: target.runtime.proc, generation: target.generation}
	}
	target.caller = fencedMemoryCaller{target.caller, current}
	ctx, cancel := memoryReadContext(ctx, lifetime)
	return ctx, cancel, current, nil
}

// trimMemoryEngineRead keeps complete entries, highest priority first. It
// also enforces the read grant on every record, including legacy pool replies.
func trimMemoryEngineRead(read *MemorySourceRead, space string, budget int, prioritizeStanding bool) int {
	var entries []wire.MemoryEntry
	for _, page := range read.Pages {
		if page.Tagged {
			for _, e := range page.Entries {
				if mainSpace(e.OriginSpace) == mainSpace(space) && e.Status == "active" && strings.TrimSpace(e.Text) != "" {
					entries = append(entries, e)
				}
			}
		}
	}
	slices.SortStableFunc(entries, func(a, b wire.MemoryEntry) int {
		if prioritizeStanding && a.Standing != b.Standing {
			if a.Standing {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.Rank, a.Rank)
	})
	used := 0
	kept := entries[:0]
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		size := len(e.Text)
		if size <= budget-used && !seen[e.ID] {
			kept = append(kept, e)
			seen[e.ID] = true
			used += size
		}
	}
	read.Pages = []wire.MemoryEntriesResult{{Tagged: true, Entries: kept}}
	return used
}

func memoryReadContext(parent, revoked context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(revoked, cancel)
	if revoked.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}
