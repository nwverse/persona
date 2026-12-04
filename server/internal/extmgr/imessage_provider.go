package extmgr

// Manager-side scope of the official iMessage package (#16271): who may supply the Messages reader on a Mac, which
// nodes may run the package's node program, and exactly which node RPCs the package's hub program may make
// (T16271-4). The node-side hand-off (the built-in reader yielding to a running package) is T16271-3 in
// internal/node; the package's connector registration and the atomic exactly-one swap are T16271-5.
//
// T16271-6 adds providerReader: the host-side imessageSurface bridge for an approved installed row. It asks the picked
// Mac directly through the same imessageCall path the module Remote uses, with only the app's own scoped reads
// (connector.list for status, connector.chats and connector.older for pages; never keep), decodes into the
// imessagewire contract types and maps answers and failures to the same JSON, states and HTTP codes as the built-in.
// The Hand-to-Persona registry hold and the nodes.call not_handed gate are T16271-7.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// approvedIMessageProvider says rec is the official Messages package: the row of id imessage installed on this
// machine from the official market, verified with the official signing key or a retired one (officialPackage). A
// local upload, a private market's package, an upload or a remote plugin of the same id is never the approved
// provider, even when it carries the id and a node program.
func approvedIMessageProvider(rec extension.Record, specOf func(string) (string, bool)) bool {
	return rec.ID == imessagewire.ID && officialPackage(rec, specOf)
}

// applyIMessageProvider reconciles the host-side Messages surface for an installed imessage row that owns the id
// (applyIMessage's non-built-in branch, which holds imessageSettingsMu). The package's own connector is registered by
// the generic extension path (extensions.go builds its proc.Conn and addExtensionConnector atomically swaps the
// module Remote for it via Registry.Replace); here the providerReader bridge is created or replaced for the row's
// picked Mac so /api/v1/imessage keeps answering from the package's scoped reader on every build, including
// persona_core_only. Any row that is not an enabled approved official provider with exactly one picked Mac stops the
// bridge and leaves h.imessageProvider nil; the routes then answer 404 not_configured as before.
func (h *Manager) applyIMessageProvider(p *extension.Extension) {
	ctx := context.Background()
	// Every exit reconciles the registry switch after the bridge/fence state is settled. addExtensionConnector
	// registers the Messages package off for the pre-bridge ownership window; this is the single point where the
	// package is allowed to run again at the stored generic switch AND the Hand-to-Persona/visibility value. On
	// the non-approved / no-Mac exits there is no bridge hold (imessageHeld is false for a nil bridge), so the
	// ordinary stored generic switch is restored.
	settle := func() { h.applyIMessageHold(ctx) }
	if p == nil || !p.Record.Enabled || !approvedIMessageProvider(p.Record, h.marketSpec) {
		h.replaceIMessageProviderLocked(nil)
		settle()
		return
	}
	var cfg struct {
		Machines []string `json:"machines"`
	}
	_ = json.Unmarshal(p.Record.Config, &cfg)
	if len(cfg.Machines) == 0 || cfg.Machines[0] == "" {
		h.replaceIMessageProviderLocked(nil)
		settle()
		return
	}
	machineID := cfg.Machines[0]
	name := machineID
	if m := h.localMachine(machineID); m != nil {
		name = m.name()
	}
	if cur := h.imessageProvider.Load(); cur != nil && cur.machineID == machineID {
		// The same Mac: keep the reader and its status loop; re-apply the saved Hand-to-Persona choice and fence.
		on, err := h.imessageAI(ctx)
		if err != nil {
			on = false
			h.imessageAIPending.Store(true)
		}
		h.imessageArchive.init(on, h.store)
		cur.SetAI(on)
		// The bridge's AI state just changed (or was re-applied): move the registry switch to the held value. This
		// runs under imessageSettingsMu (applyIMessage holds it), so the lock order to connectorChange.mu holds.
		settle()
		return
	}
	reader := newProviderReader(h, machineID, name)
	on, err := h.imessageAI(ctx)
	if err != nil {
		on = false
		h.imessageAIPending.Store(true)
	}
	// Initialize the archive fence BEFORE the bridge is published and the transition hold is released: the package
	// connector is registered off for the pre-bridge window (addExtensionConnector) until this fence generation
	// matches the stored Hand-to-Persona choice, restoring the T16271-7 ordering that the Round-1 drift had
	// weakened to "before the bridge is published".
	h.imessageArchive.init(on, h.store)
	reader.SetAI(on)
	h.replaceIMessageProviderLocked(reader)
	// Publish the bridge first so imessageHeld reads the new atomic AI state, then apply the registry hold (the
	// package connector may already be registered by the generic path with its fail-closed off state).
	settle()
}

// imessageApprovedProviderWithMac reports whether the current imessage registry row is the enabled approved
// official package with a picked Mac: exactly the row applyIMessageProvider will publish a bridge for. The
// connector registration uses it to identify the brief pre-bridge ownership window where the package must stay
// registered off until the fence and bridge are ready. A non-approved row or one without a Mac has no host bridge
// hold and keeps the ordinary generic-switch restore.
func (h *Manager) imessageApprovedProviderWithMac() bool {
	row := h.imessageRow()
	if row == nil || row.Record.Source == extension.SourceBuiltin || !row.Record.Enabled ||
		!approvedIMessageProvider(row.Record, h.marketSpec) {
		return false
	}
	var cfg struct {
		Machines []string `json:"machines"`
	}
	_ = json.Unmarshal(row.Record.Config, &cfg)
	return len(cfg.Machines) > 0 && cfg.Machines[0] != ""
}

// replaceIMessageProviderLocked swaps the bridge. Callers hold imessageSettingsMu (applyIMessage / the shutdown and
// machine-online paths); the pointer itself is atomic so lock-free readers never see a torn or half-replaced value.
// The old reader's status loop is stopped so a replaced or removed provider never keeps polling the Mac.
func (h *Manager) replaceIMessageProviderLocked(next *providerReader) {
	if old := h.imessageProvider.Load(); old != nil {
		old.stop()
	}
	h.imessageProvider.Store(next)
}

// imessageProviderSnapshot returns the currently published provider bridge in one atomic load (nil when no
// approved package bridge is serving). Decision sites that need the pointer and its AI state use this single
// snapshot instead of reading the field twice.
func (h *Manager) imessageProviderSnapshot() *providerReader {
	return h.imessageProvider.Load()
}

// setIMessageAIOffAndHoldLocked records Hand to Persona as off on the current Messages surface and immediately
// applies the registry hold, BEFORE the caller runs any fallible store/fence operation or returns. Updating only
// the surface's atomic AI flag is not enough: a failed settings write or archive fence would otherwise leave
// Registry.Enabled("imessage") true with the package still running (the Round-1 fail-closed finding). Callers hold
// imessageSettingsMu; applyIMessageHold takes connectorChange(imessage).mu, preserving the mandated lock order
// imessageSettingsMu -> connectorChange.mu.
func (h *Manager) setIMessageAIOffAndHoldLocked(ctx context.Context, s imessageSurface) {
	s.SetAI(false)
	h.applyIMessageHold(ctx)
}

// imessageHeld reports whether the host is holding the official Messages package's effective connector switch at
// off even though the stored generic switch may be on: the provider bridge exists and its "Hand to Persona" atomic
// choice is off, or Inbox visibility blocks the imessage source. It is the single predicate behind the registry
// hold (the three switch sites) and the connectors-list presentation; the nodes.call gate uses
// imessageNodesCallBlocked for its one-snapshot fail-closed nil check. The brief pre-bridge registration window is
// closed directly in addExtensionConnector (the package is registered off and kept off until applyIMessageProvider
// reconciles), not by this predicate.
//
// It reads only the provider's atomic AI flag and the static visibility configuration; it takes no lock. The
// connector-preference call sites already hold connectorChange(imessage).mu, and taking imessageSettingsMu here
// would invert the mandated lock order (imessageSettingsMu -> connectorChange.mu, see manager.go). The provider
// pointer is published atomically; the race test overlaps the reads with replacement and shutdown under -race.
func (h *Manager) imessageHeld(id string) bool {
	if id != imessagewire.ID {
		return false
	}
	p := h.imessageProvider.Load()
	if p == nil {
		return false
	}
	return !p.AI() || h.inboxVisibilityBlocksSource(imessagewire.ID)
}

// imessageNodesCallBlocked is the nodes.call content gate decision from ONE provider snapshot: a missing bridge
// means the approved provider is not reconciled yet (or the caller is not the approved bridge) and content reads
// are refused fail-closed; otherwise the block is the Hand-to-Persona AI flag or an Inbox visibility block. Loading
// once keeps the nil-presence check and the AI/visibility decision from observing two different providers across a
// replacement (the Round-1 TOCTOU finding). connector.list is not a content method and is gated only by
// imessageNodeCallScope, so it stays allowed.
func (h *Manager) imessageNodesCallBlocked() bool {
	p := h.imessageProvider.Load()
	if p == nil {
		return true
	}
	return !p.AI() || h.inboxVisibilityBlocksSource(imessagewire.ID)
}

// applyIMessageHold re-applies the effective registry switch of the Messages connector after a Hand-to-Persona or
// visibility transition: the stored generic switch (h.connectorOn, including its default) AND NOT imessageHeld. It
// takes connectorChange(imessage).mu, the same per-id lock commitConnectorPreferences and addExtensionConnector
// hold; every AI-path caller holds imessageSettingsMu first, so the lock order is the mandated
// imessageSettingsMu -> connectorChange.mu and never the reverse. A settings read error keeps the connector off and
// marks preferences unread with connectorSettingsPending, exactly as restoreConnectorPreferences does; the next
// list or Inbox round retries the restore. When no imessage connector is registered yet there is nothing to hold.
func (h *Manager) applyIMessageHold(ctx context.Context) {
	const id = imessagewire.ID
	ch := h.connectorChange(id)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if h.connectors == nil || h.connectors.Get(id) == nil {
		return
	}
	cs, err := h.readConnectorSettings(ctx)
	if err != nil {
		ch.preferencesUnread = true
		h.connectors.StartOff(id)
		h.connectorSettingsPending.Store(true)
		return
	}
	ch.preferencesUnread = false
	on := h.connectorOn(cs, id) && !h.imessageHeld(id)
	if h.connectors.Enabled(id) != on {
		if err := h.connectors.SetEnabled(id, on); err != nil {
			h.logf("imessage: Hand-to-Persona hold switch: %v", err)
		}
	}
}

// imessageContentMethod reports whether method returns conversation content rather than the connector.list status
// read. The Hand-to-Persona hold gates exactly the four content reads the package contract scopes to keep=contacts.
func imessageContentMethod(method string) bool {
	switch method {
	case imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodChanges, imessagewire.MethodSearch:
		return true
	}
	return false
}

// providerReader is the host bridge for the approved official package's reader: the app's /api/v1/imessage routes
// ask the picked Mac through the same imessageCall -> plugin.node.call {id: imessage} path the module Remote uses,
// with only connector.list (status) and connector.chats/older (the app's pages, every conversation; no keep). Its
// Check maps the list answer exactly as modules/imessage Remote.Check does, and Explain renders the new
// hub-imessage.* keys; the zh-Hans text is byte-equal to the built-in Remote's hard-coded Chinese.
type providerReader struct {
	machineID string
	name      string // the Mac's display name, used in the owner-facing text
	call      imessagewire.Caller
	userLang  func() i18n.Lang

	mu       sync.Mutex
	status   string // the ReaderState / connectorwire state string for Detail
	errText  string // the last rendered failure or the reader's own entry error (Check-time, user language)
	guide    []string
	via      string
	lastSync time.Time
	reason   error // the mapped list-call failure, for request-language re-rendering in Detail
	noEntry  bool  // the last list had no imessage entry: not_a_mac, re-rendered per request language

	ai   atomic.Bool
	poke chan struct{} // wakes the status loop early (a page read failed, or the Mac connected)
	stop context.CancelFunc
	done chan struct{} // closed when run returns (stopped on replacement/removal or manager shutdown)
}

var _ imessageSurface = (*providerReader)(nil)

// How often the provider status loop checks: the same cadence as the module Remote's Run (5 minutes when all is
// well, 1 minute while the status is not ok).
var (
	providerCheckOK    = 5 * time.Minute
	providerCheckRetry = time.Minute
)

// newProviderReader builds the bridge with the checking state and starts its status loop. The loop's context is
// parented to the manager's Run context (h.ctx, set by Manager.Run) so ending the manager cancels the loop even if
// the bridge is not replaced first; the reader's own cancel (p.stop) stops it on replacement/removal. In tests that
// never call Run h.ctx is nil and the loop lives on context.Background until the test cleanup stops it.
func newProviderReader(h *Manager, machineID, name string) *providerReader {
	parent := h.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	p := &providerReader{
		machineID: machineID,
		name:      name,
		call:      h.imessageCall(machineID),
		userLang:  h.userLang,
		poke:      make(chan struct{}, 1),
		stop:      cancel,
		done:      make(chan struct{}),
		status:    connectorwire.StateError,
		errText: i18n.T(h.userLang(), "hub-imessage.checking",
			i18n.Args{"name": name}),
	}
	p.ai.Store(true) // the stored Hand-to-Persona choice is applied by the caller immediately after construction
	go p.run(ctx)
	return p
}

func (p *providerReader) Machine() string { return p.machineID }

func (p *providerReader) SetAI(on bool) { p.ai.Store(on) }

func (p *providerReader) AI() bool { return p.ai.Load() }

// MachineOnline pokes the loop when the reader's Mac just connected (NodeConnected ->
// Manager.imessageProviderMachineOnline), the way the registry delivers MachineOnline to the module Remote.
func (p *providerReader) MachineOnline(id string) {
	if id == p.machineID {
		p.pokeCheck()
	}
}

// pokeCheck wakes the status loop if it is waiting; a full poke channel means a wake is already pending.
func (p *providerReader) pokeCheck() {
	select {
	case p.poke <- struct{}{}:
	default:
	}
}

// run checks now and then until stopped: 5 minutes when the status is ok, 1 minute otherwise, and immediately when
// poked by a failed page read or the Mac connecting. It reads status only, never message content.
func (p *providerReader) run(ctx context.Context) {
	defer close(p.done)
	for {
		p.Check(ctx)
		wait := providerCheckOK
		p.mu.Lock()
		if p.status != string(imessagewire.ReaderStateOK) {
			wait = providerCheckRetry
		}
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-p.poke:
		case <-time.After(wait):
		}
	}
}

// Check asks the Mac whether its Messages can be read and keeps the answer for Detail, mirroring the module
// Remote.Check line for line over the imessagewire contract types.
func (p *providerReader) Check(ctx context.Context) {
	var list imessagewire.ReaderList
	err := p.call(ctx, imessagewire.MethodList, map[string]any{}, &list)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.guide, p.via = nil, ""
	p.reason, p.noEntry = nil, false
	if err != nil {
		p.status = connectorwire.StateError
		p.reason = err
		p.errText = p.explain(err, p.userLang())
		return
	}
	for _, entry := range list.Connectors {
		if entry.ID == imessagewire.ReaderID(imessagewire.ID) {
			p.status = string(entry.State)
			p.errText = string(entry.Error)
			p.guide = entry.Guide
			p.via = entry.Via
			if entry.State == imessagewire.ReaderStateOK {
				p.lastSync = time.Now().UTC()
			}
			return
		}
	}
	p.status = connectorwire.StateNotConfigured
	p.noEntry = true
	p.errText = i18n.T(p.userLang(), "hub-imessage.not_a_mac", i18n.Args{"name": p.name})
}

// Detail is the status for the app. Synthesized failure text is re-rendered in the request language (the background
// Check stores the user language for the connector row); the reader's own entry error and guide are copied verbatim,
// exactly as the module Remote copies them.
func (p *providerReader) Detail(_ context.Context, lang i18n.Lang) imessagewire.Detail {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := imessagewire.Detail{
		Machine: p.name,
		Status:  p.status,
		Error:   p.errText,
		Guide:   slices.Clone(p.guide),
		Via:     p.via,
		AI:      p.ai.Load(),
	}
	switch {
	case p.status == connectorwire.StateError && p.reason != nil:
		d.Error = p.explain(p.reason, lang)
	case p.status == connectorwire.StateNotConfigured && p.noEntry:
		d.Error = i18n.T(lang, "hub-imessage.not_a_mac", i18n.Args{"name": p.name})
	}
	return d
}

// lastCheck returns the reader's most recent connector.list answer as the connectors-list row presents it while
// the registry hold masks the connector's own disabled status: the state string, the stored error text and cloned
// guide/via. It takes only the reader's mutex; the request-language re-rendering of synthesized failures happens
// in Detail for the /api/v1/imessage route, while the list row shows the last check's stored words exactly as the
// module Remote's Status does for its row.
func (p *providerReader) lastCheck() (status, errText string, guide []string, via string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status, p.errText, slices.Clone(p.guide), p.via
}

// ChatsPage is the app's conversation page: connector.chats with id/limit/before and no keep (every conversation,
// as the built-in Messages view reads).
func (p *providerReader) ChatsPage(ctx context.Context, limit int, before string) (any, error) {
	var page imessagewire.ChatsPage
	err := p.readPage(ctx, imessagewire.MethodChats, map[string]any{
		"id": imessagewire.ID, "limit": limit, "before": before,
	}, &page)
	return page, err
}

// MessagesPage is one conversation's page: the id shape is checked before anything is sent to the Mac, then
// connector.older with id/chat/limit/before.
func (p *providerReader) MessagesPage(ctx context.Context, chat string, limit int, before string) (any, error) {
	if !imessagewire.ValidChat(chat) {
		return imessagewire.MessagesPage{}, imessagewire.ErrNoChat
	}
	var page imessagewire.MessagesPage
	err := p.readPage(ctx, imessagewire.MethodOlder, map[string]any{
		"id": imessagewire.ID, "chat": chat, "limit": limit, "before": before,
	}, &page)
	return page, err
}

// readPage runs a content read and wakes an immediate status Check on the failures the built-in Remote also refreshes
// for (missing permission, old node, offline), so the status and the settings steps catch up with the page error.
func (p *providerReader) readPage(ctx context.Context, method string, params map[string]any, out any) error {
	err := p.call(ctx, method, params, out)
	if errors.Is(err, imessagewire.ErrNoPermission) || errors.Is(err, imessagewire.ErrNodeTooOld) || errors.Is(err, imessagewire.ErrOffline) {
		p.pokeCheck()
	}
	return err
}

// Explain is err in the request language for the app; the zh-Hans renderings are byte-equal to the module Remote's
// hard-coded Chinese explanations for the same Mac name.
func (p *providerReader) Explain(err error, lang i18n.Lang) string {
	return p.explain(err, lang)
}

func (p *providerReader) explain(err error, lang i18n.Lang) string {
	nameArgs := i18n.Args{"name": p.name}
	switch {
	case errors.Is(err, imessagewire.ErrOffline):
		return i18n.T(lang, "hub-imessage.offline", nameArgs)
	case errors.Is(err, imessagewire.ErrNodeTooOld):
		return i18n.T(lang, "hub-imessage.node_too_old", nameArgs)
	case errors.Is(err, imessagewire.ErrNoPermission):
		return i18n.T(lang, "hub-imessage.no_permission", nameArgs)
	case errors.Is(err, imessagewire.ErrNoChat):
		return i18n.T(lang, "hub-imessage.no_chat", nameArgs)
	case errors.Is(err, imessagewire.ErrReaderNotRunning):
		return i18n.T(lang, "hub-imessage.reader_starting", nameArgs)
	default:
		return i18n.T(lang, "hub-imessage.read_failed", i18n.Args{"name": p.name, "error": err.Error()})
	}
}

// builtinNodeHandoffs are the built-in program ids whose node program an installed package of the same id may replace
// on a node that announces them in node.info's builtin_handoffs (internal/node/builtin.go). The manager table mirrors
// the node's fixed table so both sides apply the hand-off and its scope to the same ids. Only imessage is handed
// off; cua, ego and iphone are never added.
var builtinNodeHandoffs = []string{imessagewire.ID}

// builtinNodeHandoff reports whether id is one of the built-in programs a package may take over.
func builtinNodeHandoff(id string) bool {
	return slices.Contains(builtinNodeHandoffs, id)
}

// handsOff reports whether m's node announced id in node.info's builtin_handoffs. An older node omits the additive
// field, so the manager never starts the package's node program there: the node keeps answering through its built-in
// reader and the machine row says its personad is too old.
func (m *Machine) handsOff(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.info.BuiltinHandoffs, id)
}

// imessageNodeCallScope is the scoped reader contract for the official package's hub program calling nodes.call for
// id imessage (design §3): connector.list is the status read and needs no keep mode; the content reads
// (connector.chats/older/changes/search) are allowed only with keep=contacts, the conversations with contacts the
// assistant may use. The host's own Messages view reads every conversation (keep all) through the module Remote's
// imessageCall path and never passes this gate. Every other method or keep mode is permission_denied.
//
// The additional content condition that Hand to Persona is on and Inbox visibility does not block imessage is
// enforced right after this scope check in nodesCall with the imessagewire.CodeNotHanded error (T16271-7).
func imessageNodeCallScope(method string, params json.RawMessage) error {
	var p struct {
		Keep string `json:"keep"`
	}
	_ = json.Unmarshal(params, &p)
	switch method {
	case imessagewire.MethodList:
		return nil
	case imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodChanges, imessagewire.MethodSearch:
		if p.Keep == imessagewire.KeepContacts {
			return nil
		}
	}
	return &rpc.Error{Code: extension.CodePermissionDenied, Message: "nodes.call: the Messages reader answers only connector.list, and connector.chats/older/changes/search with keep contacts"}
}
