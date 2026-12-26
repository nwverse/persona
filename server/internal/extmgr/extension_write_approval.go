package extmgr

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Per-extension write-tool approval skip (docs/extensions/extensions.md "Serving the write tools"):
// an extension cannot declare itself auto-approved in its manifest. Only the owner (a full-access device) may opt in
// per extension to skip per-call approval cards for its non-outward write tools (contributes.mcp_tools items with
// access: write or mixed and audience != human_external). Outward write tools (audience: human_external, mcpOutward)
// always remain owner-gated regardless of this switch. Uninstalling an extension forgets its choice so reinstalling
// the same ID starts with approval required by default.

const (
	extensionWriteApprovalKey   = "extensions.write_approval"
	auditExtensionWriteApproval = "write_approval"
)

type writeApprovalSettings struct {
	// Skip records the extensions (keyed by Record.StorageKey()) whose non-outward mcp_tools writes skip per-call
	// approval cards. Absent or false means approval is required on every call.
	Skip map[string]bool `json:"skip,omitempty"`
	// SkipGenerations binds each opted-in StorageKey to the installation generation (writeApprovalInstallToken) that
	// received consent. Kept additive beside Skip for rolling upgrades; when present, a reinstalled package with a
	// different generation fails closed (false) even if an earlier write raced with uninstall/reinstall.
	SkipGenerations map[string]string `json:"skip_generations,omitempty"`
}

type extensionWriteApprovals struct {
	mu         sync.Mutex
	save       sync.Mutex // serializes store writes of the latest snapshot
	loaded     bool
	settings   writeApprovalSettings
	beforeSave func() // test hook invoked inside save.Lock just before PutSetting
}

func (s writeApprovalSettings) clone() writeApprovalSettings {
	s.Skip = maps.Clone(s.Skip)
	s.SkipGenerations = maps.Clone(s.SkipGenerations)
	return s
}

// canonicalStoredTime normalizes t to UTC microsecond precision, matching Postgres timestamptz columns
// (plugins.installed_at / plugins.updated_at). A zero timestamp stays "".
func canonicalStoredTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// writeApprovalInstallToken identifies the installation slot of p (persisted in SkipGenerations). It survives in-place
// upgrades and config updates (which preserve InstalledAt) while changing on uninstall + reinstall.
func writeApprovalInstallToken(p *extension.Extension) string {
	if p == nil {
		return ""
	}
	return strings.Join([]string{
		p.Record.StorageKey(),
		canonicalStoredTime(p.Record.InstalledAt),
	}, "\x00")
}

// writeApprovalInstallGeneration identifies one concrete persisted package generation of p for persona_settings
// approval-card staleness checks, using database-stored microsecond timestamp precision so durable cards remain valid
// across a manager restart and Postgres reload while rejecting uninstall/reinstall, upgrade/rollback, or revision changes.
func writeApprovalInstallGeneration(p *extension.Extension) string {
	if p == nil {
		return ""
	}
	return strings.Join([]string{
		p.Record.StorageKey(),
		p.Record.Source,
		p.Record.Version,
		canonicalStoredTime(p.Record.InstalledAt),
		canonicalStoredTime(p.Record.UpdatedAt),
	}, "\x00")
}

func (s writeApprovalSettings) skipEnabledFor(p *extension.Extension) bool {
	if p == nil {
		return false
	}
	key := p.Record.StorageKey()
	if !s.Skip[key] {
		return false
	}
	if pinned, ok := s.SkipGenerations[key]; ok && pinned != "" && pinned != writeApprovalInstallToken(p) {
		return false
	}
	return true
}

// hasSkippableWriteTools reports whether p's full manifest declares at least one mcp_tools item that is write-capable
// (access write or mixed) and not an outward write (audience != human_external). Extensions without any eligible tool
// expose no skip_write_approval switch in the API or UI.
func hasSkippableWriteTools(p *extension.Extension) bool {
	if p == nil || p.Full == nil {
		return false
	}
	for _, item := range p.Full.MCPTools() {
		if item.Access != wire.MCPToolAccessRead && !mcpOutward(item) {
			return true
		}
	}
	return false
}

func (ps *extensions) loadWriteApprovals(ctx context.Context) error {
	if ps == nil {
		return nil
	}
	wa := &ps.writeApprovals
	wa.mu.Lock()
	defer wa.mu.Unlock()
	if wa.loaded {
		return nil
	}
	if ps.h != nil && ps.h.store != nil {
		var s writeApprovalSettings
		if _, err := ps.h.store.Setting(ctx, extensionWriteApprovalKey, &s); err != nil {
			return err
		}
		wa.settings = s
	}
	wa.loaded = true
	return nil
}

// skipWriteApproval reports whether the owner opted in to skipping per-call approval cards for p's non-outward
// mcp_tools writes. Errors loading settings fail closed (false: still ask for approval).
func (ps *extensions) skipWriteApproval(ctx context.Context, p *extension.Extension) bool {
	if ps == nil || p == nil {
		return false
	}
	if err := ps.loadWriteApprovals(ctx); err != nil {
		ps.logf("extensions: loading write-approval settings: %v", err)
		return false
	}
	wa := &ps.writeApprovals
	wa.mu.Lock()
	defer wa.mu.Unlock()
	return wa.settings.skipEnabledFor(p)
}

// setWriteApproval persists the owner's skip choice for p and records an extension audit entry.
func (ps *extensions) setWriteApproval(ctx context.Context, p *extension.Extension, skip bool, who string) error {
	return ps.setWriteApprovalGuarded(ctx, p, skip, who, "", false, false)
}

// setWriteApprovalForGeneration atomically verifies under the write-approval save lock that the extension identified by
// id still matches expectedGeneration and expectedBefore before persisting skip bound to that installation generation.
// If the extension was uninstalled, reinstalled, upgraded, or toggled concurrently, nothing is written and approval.ErrStale
// is returned. Even if an uninstall/reinstall races with the store write itself, SkipGenerations pins the persisted
// entry to expectedInstallToken so the new package generation still reads false.
func (ps *extensions) setWriteApprovalForGeneration(
	ctx context.Context,
	id string,
	expectedGeneration string,
	expectedBefore bool,
	skip bool,
	who string,
	settingKey string,
) error {
	if ps == nil || ps.reg == nil {
		return fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", settingKey, approval.ErrStale)
	}
	return ps.setWriteApprovalGuarded(ctx, nil, skip, who, id, true, expectedBefore, expectedGeneration, settingKey)
}

func (ps *extensions) setWriteApprovalGuarded(
	ctx context.Context,
	p *extension.Extension,
	skip bool,
	who string,
	guardID string,
	guarded bool,
	expectedBefore bool,
	guardArgs ...string,
) error {
	if err := ps.loadWriteApprovals(ctx); err != nil {
		return err
	}
	var expectedGeneration, settingKey string
	if guarded && len(guardArgs) >= 2 {
		expectedGeneration, settingKey = guardArgs[0], guardArgs[1]
	}
	wa := &ps.writeApprovals
	wa.save.Lock()
	target := p
	if guarded {
		live := ps.reg.Snapshot(guardID)
		if live == nil || live.ReadOnly() || live.Record.Source == extension.SourceDev || !hasSkippableWriteTools(live) || writeApprovalInstallGeneration(live) != expectedGeneration {
			wa.save.Unlock()
			return fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", settingKey, approval.ErrStale)
		}
		target = live
	}
	key := target.Record.StorageKey()
	token := writeApprovalInstallToken(target)
	wa.mu.Lock()
	if guarded && wa.settings.skipEnabledFor(target) != expectedBefore {
		wa.mu.Unlock()
		wa.save.Unlock()
		return fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", settingKey, approval.ErrStale)
	}
	candidate := wa.settings.clone()
	if skip {
		if candidate.Skip == nil {
			candidate.Skip = map[string]bool{}
		}
		candidate.Skip[key] = true
		if candidate.SkipGenerations == nil {
			candidate.SkipGenerations = map[string]string{}
		}
		candidate.SkipGenerations[key] = token
	} else {
		delete(candidate.Skip, key)
		delete(candidate.SkipGenerations, key)
	}
	out := candidate.clone()
	beforeSave := wa.beforeSave
	wa.mu.Unlock()
	if beforeSave != nil {
		beforeSave()
	}
	if guarded {
		live := ps.reg.Snapshot(guardID)
		if live == nil || live.ReadOnly() || live.Record.Source == extension.SourceDev || !hasSkippableWriteTools(live) || writeApprovalInstallGeneration(live) != expectedGeneration {
			wa.save.Unlock()
			return fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", settingKey, approval.ErrStale)
		}
	}
	if ps.h != nil && ps.h.store != nil {
		if err := ps.h.store.PutSetting(ctx, extensionWriteApprovalKey, out); err != nil {
			wa.save.Unlock()
			return err
		}
	}
	wa.mu.Lock()
	wa.settings = candidate
	wa.mu.Unlock()
	wa.save.Unlock()
	if ps.h != nil {
		ps.h.audit(ctx, target.Record.ID, auditExtensionWriteApproval, who, map[string]any{"skip": skip})
	}
	ps.logf("extension %s: skip_write_approval=%v (by %s)", target.Record.ID, skip, who)
	return nil
}

// forgetWriteApproval drops the saved write-approval preference when an extension is uninstalled so reinstalling the
// same ID starts with approval required by default.
func (ps *extensions) forgetWriteApproval(ctx context.Context, key string) {
	if ps == nil || key == "" {
		return
	}
	if err := ps.loadWriteApprovals(ctx); err != nil {
		ps.logf("plugin %s: forgetting write-approval preference: %v", key, err)
		return
	}
	wa := &ps.writeApprovals
	wa.save.Lock()
	defer wa.save.Unlock()
	wa.mu.Lock()
	_, okSkip := wa.settings.Skip[key]
	_, okGen := wa.settings.SkipGenerations[key]
	if !okSkip && !okGen {
		wa.mu.Unlock()
		return
	}
	candidate := wa.settings.clone()
	delete(candidate.Skip, key)
	delete(candidate.SkipGenerations, key)
	out := candidate.clone()
	wa.mu.Unlock()
	if ps.h != nil && ps.h.store != nil {
		if err := ps.h.store.PutSetting(ctx, extensionWriteApprovalKey, out); err != nil {
			ps.logf("plugin %s: forgetting write-approval preference: %v", key, err)
			return
		}
	}
	wa.mu.Lock()
	wa.settings = candidate
	wa.mu.Unlock()
}

// decorateWriteApproval populates ExtensionView.SkipWriteApproval only when p declares at least one eligible
// non-outward write tool.
func (ps *extensions) decorateWriteApproval(ctx context.Context, v *ExtensionView, p *extension.Extension) {
	if !hasSkippableWriteTools(p) {
		return
	}
	skip := ps.skipWriteApproval(ctx, p)
	v.SkipWriteApproval = &skip
}

// writeApprovalRoutes registers PUT /api/v1/extensions/{id}/-/write-approval for full-access user devices (never
// an extension token).
func (h *Manager) writeApprovalRoutes(api *http.ServeMux, full func(f func(w http.ResponseWriter, r *http.Request, p *extension.Extension)) http.HandlerFunc) {
	api.HandleFunc("PUT /api/v1/extensions/{id}/-/write-approval", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		if principalOf(r.Context()).Extension != "" {
			writeExtensionResponseErr(w, r, http.StatusForbidden, i18n.ErrEnglish("extension-status.read_only_device"))
			return
		}
		var in struct {
			Skip *bool `json:"skip"`
		}
		if !readExtensionJSON(w, r, &in) {
			return
		}
		if in.Skip == nil {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", errors.New("skip: true or false"))
			return
		}
		if !hasSkippableWriteTools(p) {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "no_write_tools", i18n.Err("hub-extension_routes.no_write_tools"))
			return
		}
		if err := h.extensions.setWriteApproval(r.Context(), p, *in.Skip, actor(r)); err != nil {
			writeExtensionResponseError(w, r, http.StatusInternalServerError, "internal", err)
			return
		}
		d, ok := h.extensions.detailSnapshot(r.Context(), p.Record.ID)
		if !ok {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, d))
	}))
}
