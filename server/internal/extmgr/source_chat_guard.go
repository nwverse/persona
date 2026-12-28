package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/sandboxmedia"
	"github.com/nwverse/persona/server/internal/extmgr/sourcechat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Same-source /agent duplicate-send guard.
//
// The decision, anchor reading and fold normalization live in
// internal/extmgr/sourcechat (the extmgr root package is only allowed to
// shrink by the archguard ratchet). This file wires the root Store and the
// optional Postgres peer resolver and returns the model-facing error result.

const sourceGuardRefusalKey = sourcechat.RefusalKey

// sourceChatSendRefusal runs the shared guard and returns the effective call
// name/args after fold unwrapping and source-topic backfill.
func (h *Manager) sourceChatSendRefusal(ctx context.Context, by asker, name string, args json.RawMessage) (proto.ToolResult, bool, string, json.RawMessage) {
	if h.store == nil {
		return proto.ToolResult{}, false, name, args
	}
	resolvePeer := h.larkxPeerUser
	if resolvePeer == nil {
		if database, ok := h.store.(*db.DB); ok {
			resolvePeer = database.LarkxPeerUserForChat
		}
	}
	decision := sourcechat.NewGuard(h.store, resolvePeer).
		Check(ctx, by.session, name, args)
	if decision.Blocked() {
		return proto.TextResult(decision.Text(), true), true, decision.Name(), decision.Args()
	}
	return proto.ToolResult{}, false, decision.Name(), decision.Args()
}

// mediaRelayArgs prepares host-file relays for a connector action before the
// gate. It only acts when the connector declares local file args and its
// extension runs in the active Linux sandbox; every other call passes through
// unchanged. A refusal for a declared file is returned as the tool result text
// so the model can correct the path instead of opening a confirmation card.
func (h *Manager) mediaRelayArgs(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	// The commitment field is hub-issued only; drop any forged copy before the
	// sandbox/declaration checks so a non-relayed call can never verify or clean
	// a caller-chosen path.
	args = sandboxmedia.StripCommitment(args)
	if h.connectors == nil || runtime.GOOS != "linux" || h.extensions == nil || h.extensions.reg == nil {
		return args, nil
	}
	c := h.connectors.Owner(name)
	if c == nil {
		return args, nil
	}
	declared := c.Manifest().LocalFileArgs
	if len(declared) == 0 || !fromExtension(c.ID()) {
		return args, nil
	}
	p := h.extensionProvidingConnector(c.ID())
	if p == nil {
		return args, nil
	}
	st := h.extensions.sandboxOf(ctx, p)
	if !st.applies || !st.Enabled || !st.Active {
		return args, nil
	}
	dataDir := h.extensions.reg.DataDir(p.Record.ID)
	relay, err := sandboxmedia.Prepare(ctx, dataDir, args, setOf(declared))
	if err != nil {
		var refused *sandboxmedia.ErrRefused
		if errors.As(err, &refused) {
			return args, &mediaRelayError{text: mediaRelayText(h.userLang(), refused.Code())}
		}
		// Infrastructure failure: leave the original args to the extension,
		// which reports its own file error rather than blocking the tool.
		return args, nil
	}
	if relay == nil {
		return args, nil
	}
	return relay.Args(), nil
}

type mediaRelayError struct{ text string }

func (e *mediaRelayError) Error() string { return e.text }

// mediaRelayText maps a stable relay refusal code to localized, model-facing
// copy. Unknown codes fall back to a generic localized message.
func mediaRelayText(lang i18n.Lang, code string) string {
	key := "connector-gate.media_" + code
	if text := i18n.T(lang, key); text != key {
		return text
	}
	return i18n.T(lang, "connector-gate.media_generic")
}

func (h *Manager) extensionProvidingConnector(connectorID string) *extension.Extension {
	if h.extensions == nil || h.extensions.reg == nil {
		return nil
	}
	for _, p := range h.extensions.reg.List() {
		if p.Manifest == nil {
			continue
		}
		for _, item := range p.Manifest.Connectors() {
			if item.ID == connectorID {
				return p
			}
		}
	}
	return nil
}

// verifyMediaRelay re-checks host files and staged copies immediately before
// actions.do. Args without relay commitments pass through.
func verifyMediaRelay(lang i18n.Lang, args json.RawMessage) error {
	if err := sandboxmedia.Verify(args); err != nil {
		var refused *sandboxmedia.ErrRefused
		if errors.As(err, &refused) {
			return errors.New(mediaRelayText(lang, refused.Code()))
		}
		return err
	}
	return nil
}

func cleanupMediaRelay(args json.RawMessage) {
	sandboxmedia.Cleanup(args)
}

func setOf(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}
	return out
}
