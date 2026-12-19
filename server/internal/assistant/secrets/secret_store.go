package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// secretStoreErrMessage maps structured, non-secret SecretError codes from StoreSecret to clear actionable messages
// without ever forwarding raw op/provider error text.
func secretStoreErrMessage(err error, fallback string, committed bool) string {
	var se *extmgr.SecretError
	if !errors.As(err, &se) {
		return fallback
	}
	suffix := "; nothing was written"
	if committed {
		suffix = "; check item metadata before retrying"
	}
	switch se.Code {
	case "authorization_required":
		return "1Password CLI authorization for the resident extension process is required before this write; no desktop prompt was triggered by the store check. On the configured computer open Settings › Extensions › 1Password › Connection, click Check again and approve the 1Password prompt, then retry the secret store operation" + suffix
	case "locked", "not_signed_in":
		return "1Password on the resident computer is locked or op is not authorized; unlock 1Password and re-authorize op in Settings › Extensions › 1Password › Connection before retrying (no desktop prompt was triggered)" + suffix
	case "op_missing":
		return "1Password CLI (op) is not installed on the configured resident computer" + suffix
	case "offline":
		return "the configured 1Password computer is offline" + suffix
	case "not_found":
		return "the target 1Password vault or item was not found; check vault/item IDs with `personad tool onepassword_vaults` or `personad tool onepassword_search`" + suffix
	case "rate_limited":
		return "1Password rate limit reached; wait before retrying" + suffix
	case "refused":
		return "1Password refused this storage target (passkeys, attachments, unsupported section, or item changed)" + suffix
	}
	return fallback
}

// secretStoreErrResult preserves structured proto.ToolError* kinds alongside the fixed non-secret message so
// `personad tool secret_store` returns accurate exit codes (unavailable / rate_limited / failed).
func secretStoreErrResult(err error, fallback string, committed bool) proto.ToolResult {
	msg := secretStoreErrMessage(err, fallback, committed)
	var se *extmgr.SecretError
	if errors.As(err, &se) {
		switch se.Code {
		case "authorization_required", "locked", "not_signed_in", "op_missing", "offline":
			return proto.ErrorResult(proto.ToolErrorUnavailable, msg, 0)
		case "rate_limited":
			return proto.ErrorResult(proto.ToolErrorRateLimited, msg, 0)
		}
	}
	return proto.TextResult(msg, true)
}

type secretStorage interface {
	SecretProviderOf(string) (extension.SecretProvider, bool)
	StoreSecret(context.Context, extension.SecretProvider, wire.SecretStoreParams, string) (wire.SecretStoreResult, error)
}
type storePending struct {
	target               wire.SecretStoreTarget
	provider             extension.SecretProvider
	machine, session, by string
	until                time.Time
}

// Approvals are the 1Password writes the user approved on a card and the Agent has yet to commit, by the key the
// provider prepared for each: one commit each, from the session that asked, within two minutes, at most 128 at a time.
type Approvals struct {
	mu      sync.Mutex
	pending map[string]storePending
}

// Tool arguments hold metadata or sealed bytes, never paths or plaintext. Source files are CLI-local.
type storeToolArgs struct {
	Phase  string                 `json:"phase"`
	Target wire.SecretStoreTarget `json:"target"`
	KeyID  string                 `json:"key_id,omitempty"`
	Sealed string                 `json:"sealed,omitempty"`
}

func decodeStore(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return errors.New("invalid secret storage request")
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("invalid secret storage request")
	}
	return nil
}

// secretStoreSessionProbeBudget bounds the live node check after a hub cache
// miss. A timeout is uncertainty, never proof that the caller is unknown.
const secretStoreSessionProbeBudget = 8 * time.Second

type sessionProbeResult uint8

const (
	sessionProbeAbsent sessionProbeResult = iota
	sessionProbePresent
	sessionProbeUncertain
)

func localCallerRow(machine, session string) proto.Session {
	return proto.Session{MachineID: machine, SessionID: session}
}

// matchSessionID accepts the row's primary id, any machine-known alias, or one
// unambiguous id prefix. Ambiguous prefixes fail closed instead of choosing a
// conversation to authorize.
func matchSessionID(list []proto.Session, id string) (proto.Session, bool) {
	if id == "" {
		return proto.Session{}, false
	}
	var match proto.Session
	matches := 0
	for _, row := range list {
		// Host.Sessions also carries archive-only rows; this fallback is for a
		// session the node currently lists, not one only the archive remembers.
		if row.Archived || row.IsDeleted() {
			continue
		}
		names := proto.SessionNamesID(row, id)
		prefix := len(id) >= 8 && strings.HasPrefix(row.SessionID, id)
		if names || prefix {
			match = row
			matches++
		}
	}
	return match, matches == 1
}

func unknownSessionProbeMethod(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == "unknown_method" || re.Code == "method_not_found") {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown method") || strings.Contains(msg, "method_not_found")
}

// probeNodeSession asks the node's fresh inventory without rebuilding that
// inventory. An older node without sessions.exists gets the existing full list
// method. Transport errors and stale inventories remain uncertain.
func (c *Component) probeNodeSession(ctx context.Context, machine, session string) (proto.Session, sessionProbeResult) {
	probeCtx, cancel := context.WithTimeout(ctx, secretStoreSessionProbeBudget)
	defer cancel()
	var answer struct {
		Exists *bool `json:"exists"`
	}
	err := c.host.Call(probeCtx, machine, devicewire.MethodSessionsExists, map[string]any{"session_id": session}, &answer)
	if err == nil && probeCtx.Err() == nil && answer.Exists != nil {
		if *answer.Exists {
			return localCallerRow(machine, session), sessionProbePresent
		}
		return proto.Session{}, sessionProbeAbsent
	}
	if err == nil || !unknownSessionProbeMethod(err) {
		return proto.Session{}, sessionProbeUncertain
	}
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := c.host.Call(probeCtx, machine, devicewire.MethodSessionsList, map[string]any{}, &list); err != nil || probeCtx.Err() != nil {
		return proto.Session{}, sessionProbeUncertain
	}
	if row, ok := matchSessionID(list.Sessions, session); ok {
		return row, sessionProbePresent
	}
	return proto.Session{}, sessionProbeAbsent
}

// resolveUnlistedSession resolves a caller absent from the hub's exact-id
// cache. A node attestation covers a locally verified process whose session is
// hidden by the display filter or has not reached the hub yet. Otherwise a
// live node hit, an alias/prefix row, or a logical-index row proves presence.
// A failed index/list read or probe is uncertain: the caller is still refused,
// but with a retryable unavailable result rather than a false "unknown session".
func (c *Component) resolveUnlistedSession(ctx context.Context, machine, session string, attested bool) (proto.Session, sessionProbeResult) {
	if attested {
		return localCallerRow(machine, session), sessionProbePresent
	}
	row, probe := c.probeNodeSession(ctx, machine, session)
	if probe == sessionProbePresent {
		return row, sessionProbePresent
	}
	list, err := c.host.Sessions(ctx, machine)
	if err != nil {
		return proto.Session{}, sessionProbeUncertain
	}
	if row, ok := matchSessionID(list, session); ok {
		return row, sessionProbePresent
	}
	if probe == sessionProbeUncertain {
		return proto.Session{}, sessionProbeUncertain
	}
	return proto.Session{}, sessionProbeAbsent
}

// resolveCallerSession applies the cached, assistant, node-attested and live
// fallbacks. uncertain is true only when presence could not be established; a
// false known result with uncertain false is an authoritative absence.
func (c *Component) resolveCallerSession(ctx context.Context, machine, session string, asAssistant bool) (row proto.Session, known, uncertain bool) {
	row, known = c.host.ListedSession(machine, session)
	if known {
		return row, true, false
	}
	if asAssistant && session != "" && c.host.AssistantCaller(ctx, machine, session) {
		if r, ok := c.host.Session(ctx, machine, session); ok {
			row = r
		}
		return row, true, false
	}
	attested := assistantwire.VerifiedSecretStoreCaller(ctx, session)
	row, probe := c.resolveUnlistedSession(ctx, machine, session, attested)
	switch probe {
	case sessionProbePresent:
		return row, true, false
	case sessionProbeUncertain:
		return proto.Session{}, false, true
	default:
		return proto.Session{}, false, false
	}
}

// Store is the secret_store tool, which machine's session (an Agent's, or the assistant's own conversation when
// asAssistant) calls with raw: prepare puts the target on a card and, once a device the hub vouched for approved it,
// has the provider prepare the one write; commit hands the provider the sealed fields of that write and answers only
// the fields' op:// references.
func (c *Component) Store(ctx context.Context, machine, session string, raw json.RawMessage, asAssistant bool) proto.ToolResult {
	bad := func(msg string) proto.ToolResult { return proto.TextResult(msg, true) }
	if len(raw) > wire.SecretStoreSealedMost*2 {
		return bad("secret storage request too large")
	}
	var a storeToolArgs
	if decodeStore(raw, &a) != nil || a.Target.Validate() != nil {
		return bad("invalid secret storage metadata; use personad tool secret_store --from-file with field files")
	}
	hs, ok := c.host.Refs().(secretStorage)
	if !ok || !c.host.Hello(ctx).SecretHandoffGate || !c.host.KnowsMachine(machine) {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "secret storage is unavailable on this manager or computer", 0)
	}
	row, known, uncertain := c.resolveCallerSession(ctx, machine, session, asAssistant)
	if uncertain {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "could not verify the local Agent session right now; retry in a moment; nothing was written", 0)
	}
	if !known {
		return bad("secret storage requires a known local Agent session")
	}
	guest, err := c.host.IsGuestSession(ctx, machine, session)
	if err != nil {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "could not verify the session's guest status right now; retry in a moment; nothing was written", 0)
	}
	if guest {
		return bad("secret storage is unavailable in this session")
	}
	prov, on := hs.SecretProviderOf("op://store/target/field")
	if !on {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "no enabled op secret provider", 0)
	}
	in := wire.SecretStoreParams{Phase: a.Phase, Target: a.Target, Machine: machine, Session: session, KeyID: a.KeyID, Sealed: a.Sealed}
	by := ""
	switch a.Phase {
	case "prepare":
		if a.KeyID != "" || len(a.Sealed) != 0 {
			return bad("invalid secret storage preparation")
		}
		in.Phase = "describe"
		desc, err := hs.StoreSecret(ctx, prov, in, "")
		if err != nil {
			return secretStoreErrResult(err, "could not describe the secret storage target", false)
		}
		if desc.Target.Validate() != nil {
			return bad("could not describe the secret storage target")
		}
		in.Target = desc.Target
		agent := strings.TrimSpace(row.Title)
		if agent == "" {
			agent = session
		}
		vaultLabel := desc.VaultName + " (" + in.Target.Vault + ")"
		itemLabel := in.Target.Title
		if in.Target.Item != "" {
			itemLabel += " (" + in.Target.Item + ")"
		}
		l := c.host.Lang(ctx)
		operation := i18n.T(l, "assistant-secret_store."+in.Target.Operation)
		input := proto.SecretHandoffInput{Agent: agent, MachineName: c.host.MachineName(machine), StoreOperation: in.Target.Operation, Prompt: i18n.T(l, "assistant-secret_store.note")}
		for _, f := range in.Target.Fields {
			input.Variables = append(input.Variables, proto.SecretHandoffVariable{Name: f.Name, Provider: prov.Extension, ProviderName: prov.Name, Title: operation + " › " + vaultLabel + " › " + itemLabel})
		}
		cardRaw, _ := json.Marshal(input)
		now := time.Now().UTC()
		ix := proto.Interaction{ID: "ix_" + randomHex(12), MachineID: machine, SessionID: session, SessionTitle: row.Title, Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool, ToolTitle: i18n.T(l, "assistant-secret_store.title"), ToolInput: cardRaw,
			Summary: i18n.T(l, "assistant-secret_store.summary", i18n.Args{"agent": agent, "machine": c.host.MachineName(machine), "operation": operation, "item": itemLabel, "vault": vaultLabel, "count": len(in.Target.Fields)}), CreatedAt: now, ExpiresAt: now.Add(c.host.OwnerCardMaxWait()), SeenTTLSeconds: secondsCeil(c.host.HandoffCardWait())}
		r, err := c.host.AskSecretForm(ctx, ix)
		approver, vouched := c.host.HandoffApprover(ix.ID)
		if err != nil {
			return proto.ErrorResult(proto.ToolErrorUnanswered, "secret storage approval interrupted; nothing was written", 0)
		}
		if !vouched || !proto.SecretHandoffApproves(r) || time.Now().After(ix.ExpiresAt) {
			kind := proto.ToolErrorDeclined
			if !proto.SecretHandoffDeclines(r) && time.Now().After(ix.ExpiresAt) {
				kind = proto.ToolErrorUnanswered
			}
			return proto.ErrorResult(kind, "secret storage was not explicitly approved on its card; nothing was written", 0)
		}
		by = "device:" + approver
		in.Phase = "prepare"
		out, err := hs.StoreSecret(ctx, prov, in, by)
		if err != nil {
			return secretStoreErrResult(err, "secret storage preparation failed", false)
		}
		if out.KeyID == "" || out.Key == "" {
			return bad("secret storage preparation failed")
		}
		// A node cannot substitute a target after the card was approved.
		before, _ := json.Marshal(in.Target)
		after, _ := json.Marshal(out.Target)
		if !bytes.Equal(before, after) {
			return bad("secret storage target changed after approval")
		}
		book := c.book
		book.mu.Lock()
		defer book.mu.Unlock()
		if book.pending == nil {
			book.pending = map[string]storePending{}
		}
		for id, p := range book.pending {
			if time.Now().After(p.until) {
				delete(book.pending, id)
			}
		}
		if len(book.pending) >= 128 {
			return bad("too many pending secret writes")
		}
		book.pending[out.KeyID] = storePending{in.Target, prov, machine, session, by, time.Now().Add(2 * time.Minute)}
		b, _ := json.Marshal(out)
		return proto.TextResult(string(b), false)
	case "commit":
		book := c.book
		book.mu.Lock()
		p, found := book.pending[a.KeyID]
		// Another session cannot consume or invalidate the owner's pending operation.
		if found && p.machine == machine && p.session == session {
			delete(book.pending, a.KeyID)
		} else {
			found = false
		}
		book.mu.Unlock()
		before, _ := json.Marshal(a.Target)
		after, _ := json.Marshal(p.target)
		if !found || time.Now().After(p.until) || p.provider != prov || !bytes.Equal(before, after) || len(a.Sealed) == 0 || len(a.Sealed) > wire.SecretStoreSealedMost {
			return bad("secret storage approval is gone, changed or expired; nothing was written")
		}
		out, err := hs.StoreSecret(ctx, prov, in, p.by)
		if err != nil {
			return secretStoreErrResult(err, "secret storage failed; check item metadata before retrying", true)
		}
		// No arbitrary provider response can become a tool answer.
		refs := map[string]string{}
		var deleted []string
		for _, f := range p.target.Fields {
			if f.Delete {
				deleted = append(deleted, f.Name)
				continue
			}
			ref := out.References[f.Name]
			if scheme, valid := extension.ReferenceScheme(ref); !valid || scheme != "op" {
				return bad("secret storage completed without valid field references; do not retry blindly")
			}
			refs[f.Name] = ref
		}
		ans := map[string]any{"references": refs}
		if len(deleted) > 0 {
			ans["deleted"] = deleted
		}
		b, _ := json.Marshal(ans)
		return proto.TextResult(string(b), false)
	default:
		return bad("use personad tool secret_store --from-file; internal phase must be prepare or commit")
	}
}
