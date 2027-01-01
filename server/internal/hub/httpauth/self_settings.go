package httpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The hub's own settings persona_settings offers (docs/assistant/assistant.md "Current structure", the "Control Persona
// itself" row): the tool is the assistant's (its own settings are its own: "About me", its launcher, …), which lists
// these (app.call settings.list) and hands the actions on them to the hub (app.tool persona_settings). One registry:
// each setting says what it is, how to read it and how a change is made. Reads are free; every change is a card on the
// phone that says what changes (before → after) and is applied only when approved. What the card needs filled in (a
// password) is typed on the phone and never passes through the model. Some things are never here: the hub's and
// devices' tokens, pairing, which machines the hub reaches, permission modes.

// selfSetting is one thing Persona may change. A value setting has set; a list has add / remove.
type selfSetting struct {
	key, title, about string
	value             string // what set / add take as value, for the model
	get               func(ctx context.Context) (string, error)
	set               func(ctx context.Context, v json.RawMessage) (*selfChange, error)
	add               func(ctx context.Context, v json.RawMessage) (*selfChange, error)
	remove            func(ctx context.Context, id string) (*selfChange, error)
}

func (s selfSetting) catalogEntry() assistantwire.Setting {
	return assistantwire.Setting{Key: s.key, Title: s.title, About: s.about, Value: s.value, Actions: s.actions()}
}

// Catalog is the hub's own settings as persona_settings lists them.
func (h *SelfSettings) Catalog() []assistantwire.Setting {
	sort.Slice(h.entries, func(i, j int) bool { return h.entries[i].key < h.entries[j].key })
	list := []assistantwire.Setting{}
	for _, s := range h.entries {
		list = append(list, s.catalogEntry())
	}
	return list
}

// selfChange is a change waiting for the phone: what the card says, what it asks for, and how it is made.
type selfChange struct {
	summary string
	fields  []proto.Field
	apply   func(ctx context.Context, values map[string]string) (string, error)
}

func (s selfSetting) actions() []string {
	a := []string{"get"}
	if s.set != nil {
		a = append(a, "set")
	}
	if s.add != nil {
		a = append(a, "add")
	}
	if s.remove != nil {
		a = append(a, "remove")
	}
	return a
}

// SettingsHost connects the settings catalog to the manager bus and local machine registry.
type SettingsHost interface {
	ManagerSettings(context.Context, string) []extwire.Setting
	ManagerTool(context.Context, string, string, any) (string, error)
	Computers() []SettingComputer
	Computer(string) SettingComputer
}

type SettingComputer interface {
	ID() string
	Name() string
	ClaudeDirs(context.Context) ([]string, []proto.ClaudeDir)
	CodexDirs(context.Context) ([]string, []proto.CodexDir)
	ReadClaude(context.Context) ([]string, error)
	ReadCodex(context.Context) ([]string, error)
	WriteClaude(context.Context, []string) error
	WriteCodex(context.Context, []string) error
}

// SelfSettings is assembled per request. Only the coordinator retains pending changes.
type SelfSettings struct {
	host        SettingsHost
	entries     []selfSetting
	userLang    func() i18n.Lang
	randomHex   func(int) string
	coordinator SettingCoordinator
}

func NewSelfSettings(host SettingsHost, withStore bool, lang func() i18n.Lang, randomHex func(int) string, coordinator SettingCoordinator) *SelfSettings {
	h := &SelfSettings{host: host, userLang: lang, randomHex: randomHex, coordinator: coordinator}
	if withStore {
		h.entries = append(h.entries, h.blockedClaudeDirsSetting(), h.blockedCodexDirsSetting())
	}
	return h
}

func (h *SelfSettings) AddScalar(k, t, a, v string, g func(context.Context) (string, error), fn func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)) {
	h.entries = append(h.entries, selfSetting{key: k, title: t, about: a, value: v, get: g, set: func(c context.Context, r json.RawMessage) (*selfChange, error) {
		s, ap, err := fn(c, r)
		if err != nil {
			return nil, err
		}
		sc := &selfChange{summary: s}
		if ap != nil {
			sc.apply = func(c context.Context, _ map[string]string) (string, error) { return ap(c) }
		}
		return sc, nil
	}})
}

// Run resolves a settings tool request and coordinates approval for changes.
func (h *SelfSettings) Run(ctx context.Context, from, machine, sessionID string, args json.RawMessage,
	report func(proto.MCPWaitKind)) (string, error) {
	var a struct {
		Action string          `json:"action"`
		Key    string          `json:"key"`
		Value  json.RawMessage `json:"value"`
		ID     string          `json:"id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	all := h.entries // the list is the assistant's (it adds its own: settings.list)
	var s *selfSetting
	for i := range all {
		if all[i].key == a.Key {
			s = &all[i]
		}
	}
	if s == nil {
		for _, ms := range h.host.ManagerSettings(ctx, from) { // the caller's (mail, the sources' own rules): it does the change
			if ms.Key == a.Key {
				return h.host.ManagerTool(ctx, from, a.Action, map[string]any{"machine_id": machine, "session_id": sessionID,
					"arguments": args})
			}
		}
		return "", fmt.Errorf("no setting %q (action list shows them)", a.Key)
	}
	build := func(ctx context.Context) (*selfChange, error) {
		switch {
		case a.Action == "set" && s.set != nil:
			return s.set(ctx, a.Value)
		case a.Action == "add" && s.add != nil:
			return s.add(ctx, a.Value)
		case a.Action == "remove" && s.remove != nil:
			return s.remove(ctx, a.ID)
		default:
			return nil, fmt.Errorf("%s does not take %q (it takes %s)", s.key, a.Action, strings.Join(s.actions(), ", "))
		}
	}
	if a.Action == "get" {
		return s.get(ctx)
	}
	change, err := build(ctx)
	if err != nil {
		return "", err
	}
	if change.apply == nil {
		return change.summary, nil // nothing to change
	}
	sensitive := proto.SecretKey(s.key)
	for _, f := range change.fields {
		if f.Secret {
			sensitive = true
			break
		}
	}
	payload := map[string]any{"setting": s.title, "key": s.key, "action": a.Action}
	if sensitive {
		payload["redacted"] = true
	} else if len(bytes.TrimSpace(a.Value)) > 0 {
		if redacted := proto.RedactArgs(a.Value); redacted != "" {
			payload["value"] = json.RawMessage(redacted)
		}
	} else if a.Action == "remove" && strings.TrimSpace(a.ID) != "" {
		payload["id"] = a.ID
	}
	shown, _ := json.Marshal(payload)
	ix := proto.Interaction{ID: "ix_" + h.randomHex(6), MachineID: machine, SessionID: sessionID, Kind: proto.IxPermission,
		ToolName: "persona_settings", Summary: change.summary, ToolInput: shown, Fields: change.fields, SessionTitle: "Persona",
		DecisionClass: proto.SettingDecisionClass(s.key, a.Action, len(change.fields) > 0),
		CreatedAt:     time.Now().UTC(), ExpiresAt: time.Now().Add(15 * time.Minute).UTC()}
	original := *change
	out, err := h.coordinator.Wait(ctx, from, ix, machine+"\x00"+sessionID+"\x00"+s.key,
		func(ctx context.Context, r proto.Resolution) (string, error) {
			// Rebuild from current state and execute only that fresh operation. The
			// closure shown before a question may have captured a stale before/after.
			fresh, err := build(ctx)
			if err != nil || fresh == nil || fresh.apply == nil || fresh.summary != original.summary {
				return "", approval.ErrStale
			}
			for _, f := range fresh.fields {
				if !f.Optional && strings.TrimSpace(r.Values[f.Key]) == "" {
					return "", fmt.Errorf("%s was left empty on the phone: nothing changed", f.Label)
				}
			}
			return fresh.apply(ctx, r.Values)
		}, report)
	return out.Text, err
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（无）" // i18n-ignore: existing legacy fallback moved from internal/hub/self_settings.go
	}
	return s
}

// persona_settings agents.blocked_claude_dirs: the Claude Code config directories kept out of Agents, per machine
// (claudedirs.go). Same as the machine settings page (PUT /api/v1/machines/{mid}/claude-dirs/blocked).

func (h *SelfSettings) blockedClaudeDirsSetting() selfSetting {
	title, about, value := BlockedClaudeDirsMeta(h.userLang())
	return selfSetting{key: "agents.blocked_claude_dirs", title: title, about: about, value: value,
		get: h.getBlockedClaudeDirs, add: h.addBlockedClaudeDir, remove: h.removeBlockedClaudeDir}
}

func (h *SelfSettings) getBlockedClaudeDirs(ctx context.Context) (string, error) {
	var b strings.Builder
	for _, m := range h.host.Computers() {
		blocked, dirs := m.ClaudeDirs(ctx)
		fmt.Fprintf(&b, "%s (%s): blocked %s\n", m.ID(), m.Name(), orNone(strings.Join(blocked, ", ")))
		for _, d := range dirs {
			state := "listed"
			switch {
			case d.Default:
				state = "default, never blocked"
			case d.Blocked:
				state = "blocked"
			}
			fmt.Fprintf(&b, "  - %s (%s; %d sessions, %d running)\n", d.Path, state, d.Sessions, d.Running)
		}
	}
	if b.Len() == 0 {
		return "No machines.", nil
	}
	return b.String(), nil
}

func (h *SelfSettings) addBlockedDir(ctx context.Context, v json.RawMessage, valid func(string) bool, clean func([]string) []string, badHint, msgKey string, read func(SettingComputer, context.Context) ([]string, error), write func(SettingComputer, context.Context, []string) error) (*selfChange, error) {
	var a struct {
		Machine string `json:"machine"`
		Pattern string `json:"pattern"`
	}
	if err := json.Unmarshal(v, &a); err != nil {
		return nil, errors.New(`value must be {"machine", "pattern"}`)
	}
	m := h.host.Computer(a.Machine)
	if m == nil {
		return nil, fmt.Errorf("no machine %q", a.Machine)
	}
	p := strings.TrimSuffix(strings.TrimSpace(a.Pattern), "/")
	if len(clean([]string{p})) == 0 || !valid(p) {
		return nil, fmt.Errorf("bad pattern %q: %s", a.Pattern, badHint)
	}
	now, err := read(m, ctx)
	if err != nil {
		return nil, err
	}
	if slices.Contains(now, p) {
		return &selfChange{summary: p + " is already blocked on " + m.ID() + "."}, nil
	}
	return &selfChange{summary: i18n.T(h.userLang(), msgKey, i18n.Args{"machine": SettingComputerName(m.ID(), m.Name()), "path": p}),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			now, err := read(m, ctx)
			if err != nil {
				return "", err
			}
			if !slices.Contains(now, p) {
				now = append(now, p)
			}
			if err := write(m, ctx, now); err != nil {
				return "", err
			}
			return "Blocked " + p + " on " + m.ID() + ".", nil
		}}, nil
}

func (h *SelfSettings) removeBlockedDir(ctx context.Context, id, msgKey string, read func(SettingComputer, context.Context) ([]string, error), write func(SettingComputer, context.Context, []string) error) (*selfChange, error) {
	mid, p, ok := strings.Cut(id, ":")
	m := h.host.Computer(strings.TrimSpace(mid))
	if !ok || m == nil {
		return nil, fmt.Errorf("remove takes \"<machine id>:<pattern>\", got %q", id)
	}
	p = strings.TrimSuffix(strings.TrimSpace(p), "/")
	now, err := read(m, ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(now, p) {
		return nil, fmt.Errorf("%s is not blocked on %s (get lists the patterns)", p, m.ID())
	}
	return &selfChange{summary: i18n.T(h.userLang(), msgKey, i18n.Args{"machine": SettingComputerName(m.ID(), m.Name()), "path": p}),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			now, err := read(m, ctx)
			if err != nil {
				return "", err
			}
			if err := write(m, ctx, slices.DeleteFunc(now, func(s string) bool { return s == p })); err != nil {
				return "", err
			}
			return "Unblocked " + p + " on " + m.ID() + ".", nil
		}}, nil
}

func (h *SelfSettings) addBlockedClaudeDir(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	return h.addBlockedDir(ctx, v, proto.ValidClaudeDirPattern, proto.CleanClaudeDirPatterns,
		"a path or glob starting with / or ~/ (on Windows also a drive or share: C:\\…, \\\\server\\share\\…)",
		"hub-self_settings_claudedirs.block", SettingComputer.ReadClaude, SettingComputer.WriteClaude)
}

func (h *SelfSettings) removeBlockedClaudeDir(ctx context.Context, id string) (*selfChange, error) {
	return h.removeBlockedDir(ctx, id, "hub-self_settings_claudedirs.unblock", SettingComputer.ReadClaude, SettingComputer.WriteClaude)
}

// persona_settings agents.blocked_codex_dirs: the Codex home directories (CODEX_HOME) kept out of Agents, per
// machine (codex_dirs.go, #24650). Same as PUT /api/v1/machines/{mid}/codex-dirs/blocked.

func (h *SelfSettings) blockedCodexDirsSetting() selfSetting {
	title, about, value := BlockedCodexDirsMeta(h.userLang())
	return selfSetting{key: "agents.blocked_codex_dirs", title: title, about: about, value: value,
		get: h.getBlockedCodexDirs, add: h.addBlockedCodexDir, remove: h.removeBlockedCodexDir}
}

func (h *SelfSettings) getBlockedCodexDirs(ctx context.Context) (string, error) {
	var b strings.Builder
	for _, m := range h.host.Computers() {
		blocked, dirs := m.CodexDirs(ctx)
		fmt.Fprintf(&b, "%s (%s): blocked %s\n", m.ID(), m.Name(), orNone(strings.Join(blocked, ", ")))
		for _, d := range dirs {
			state := "listed"
			switch {
			case d.Default:
				state = "default, never blocked"
			case d.Blocked:
				state = "blocked"
			}
			fmt.Fprintf(&b, "  - %s (%s; %d sessions, %d running)\n", d.Path, state, d.Sessions, d.Running)
		}
	}
	if b.Len() == 0 {
		return "No machines.", nil
	}
	return b.String(), nil
}

func (h *SelfSettings) addBlockedCodexDir(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	return h.addBlockedDir(ctx, v, proto.ValidCodexDirPattern, proto.CleanCodexDirPatterns,
		"a path or glob starting with /, ~/ or * (on Windows also a drive or share: C:\\…, \\\\server\\share\\…)",
		"hub-self_settings_codexdirs.block", SettingComputer.ReadCodex, SettingComputer.WriteCodex)
}

func (h *SelfSettings) removeBlockedCodexDir(ctx context.Context, id string) (*selfChange, error) {
	return h.removeBlockedDir(ctx, id, "hub-self_settings_codexdirs.unblock", SettingComputer.ReadCodex, SettingComputer.WriteCodex)
}
