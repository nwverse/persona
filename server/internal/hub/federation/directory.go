package federation

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/updatelayers"
)

// The default manager: the assistant the hub starts (assistantwire.AssistantID), unless the user picked another.
const ManagerDefaultKey = "managers.default"

// ManagerBuiltinHideKey: the user asked to keep the built-in manager out of the switcher while it is not used (#9055).
const ManagerBuiltinHideKey = "managers.builtin_hide"

// Directory reads the current store on each query. This keeps a replacement store
// and the identity cache on the same generation without retaining a hub pointer.
type DirectoryStore interface {
	BusIdentityByID(context.Context, string) (*db.BusIdentity, error)
	Setting(context.Context, string, any) (bool, error)
	PendingManagerInstalls(context.Context) ([]db.ManagerInstallCode, error)
}

type Directory[S DirectoryStore] = directory[S]
type directory[S DirectoryStore] struct {
	Store                         func() (S, bool)
	Identities                    func(context.Context, S) ([]db.BusIdentity, error)
	DefaultOwner                  func(context.Context) string
	BuiltinNameCustom             func(context.Context) bool
	Live                          func() []RosterPresence
	Inbox                         func() map[string]InboxCounts
	Builtin, OwnsMachine, ValidID func(string) bool
	Language                      func(context.Context) i18n.Lang
	Main                          func(string) (string, string)
	RandomHex                     func(int) string
}

type RosterPresence = rosterPresence
type rosterPresence struct {
	ID, Name, Role, Host, MachineUID, OS, Arch, Deploy, Version string
	Since                                                       time.Time
	PendingRestart                                              bool
	Switch                                                      *assistantwire.SwitchStatus
	Capabilities                                                []string
	Tasks                                                       taskcaps.Presence
	ModuleFeatures                                              func() []string
}

type InboxCounts = inboxCounts

// A missing count differs from zero. Each event replaces this immutable snapshot.
type inboxCounts struct {
	Count           *int  `json:"count"`
	Unread          *int  `json:"unread"`
	HasOpenHandoffs *bool `json:"has_open_handoffs"`
}

// defaultManager is the manager the entries that belong to none go to (Siri, the shortcuts, the assistant page as
// the app opens): the user's pick when it is still in the roster, else the assistant.
func (h directory[S]) Default(ctx context.Context) string { id, _ := h.DefaultOrErr(ctx); return id }

// DefaultOrErr is defaultManager saying when it is the assistant only because the store did not answer.
func (h directory[S]) DefaultOrErr(ctx context.Context) (string, error) {
	s, present := h.Store()
	if !present {
		return assistantwire.AssistantID, nil
	}
	var id string
	ok, err := s.Setting(ctx, ManagerDefaultKey, &id)
	if err != nil {
		return assistantwire.AssistantID, err
	}
	if !ok || id == "" {
		return assistantwire.AssistantID, nil
	}
	b, err := s.BusIdentityByID(ctx, id)
	if err != nil {
		return assistantwire.AssistantID, err
	}
	if b == nil || b.Role != bus.RoleManager {
		return assistantwire.AssistantID, nil
	}
	return id, nil
}

// List is the roster: every manager, then the ones being installed; the default first, then by name.
func (h directory[S]) List(ctx context.Context) ([]ManagerInfo, error) {
	s, present := h.Store()
	if !present {
		return nil, errors.New("no database")
	}
	idents, err := h.Identities(ctx, s)
	if err != nil {
		return nil, err
	}
	def := h.DefaultOwner(ctx)
	hide := h.builtinHide(ctx)
	builtinNameCustom := h.BuiltinNameCustom(ctx)
	live := map[string]RosterPresence{}
	for _, p := range h.Live() {
		live[p.ID] = p
	}
	needsYou := h.Inbox()
	out := []ManagerInfo{}
	for _, b := range idents {
		if b.Role != bus.RoleManager {
			continue
		}
		builtin := h.Builtin(b.ID)
		// The built-in assistant's seeded default follows request language; an owner-chosen name (even the seed literal, recorded by the rename marker) is kept.
		m := ManagerInfo{ID: b.ID, Name: i18n.ManagerDisplayName(h.Language(ctx), builtin, b.Name, builtinNameCustom), Default: b.ID == def, Builtin: builtin,
			Host: b.Host, MachineUID: b.MachineUID, OS: b.OS, Arch: b.Arch, Deploy: b.Deploy, Version: b.Version, LastSeen: b.LastSeen}
		if p, ok := live[b.ID]; ok {
			since := p.Since
			m.Online, m.Since = true, &since
			m.Host, m.MachineUID, m.OS, m.Arch, m.Deploy, m.Version = p.Host, p.MachineUID, p.OS, p.Arch, p.Deploy, p.Version
			m.PendingRestart = p.PendingRestart
			if p.Switch != nil {
				sw := updatelayers.RedactSwitch(*p.Switch)
				m.Switch = &sw
			}
			m.InboxNeedsYou, m.InboxUnreadNeedsYou = needsYou[b.ID].Count, needsYou[b.ID].Unread
			m.InboxHasOpenHandoffs = needsYou[b.ID].HasOpenHandoffs
			m.Main, m.MainMachineID = h.Main(b.ID)
			ApplyManagerCapabilities(&m, p.Capabilities)
			m.TasksContractsV1 = p.Tasks.Contracts()
			m.TasksWriteRoutesV1 = p.Tasks.Writes()
			m.TasksInboxV1 = p.Tasks.Inbox()
			m.TasksDecisionLaterV1 = p.Tasks.DecisionLater()
			m.TasksSearchV1 = p.Tasks.Search()
			m.TasksSummaryV2 = p.Tasks.SummaryV2()
			m.TasksConversationFilter = p.Tasks.ConversationFilter()
			m.TasksRoundsV1 = p.Tasks.Rounds()
			m.TasksWriteAckV2 = p.Tasks.WriteAckV2()
			m.ModuleFeatures = p.ModuleFeatures()
		}
		if m.Builtin {
			// Not hidden while it is used: the default, a computer of its own, or something in its inbox that needs
			// the user (else the apps would mark that something waits where the switcher cannot go).
			waiting := m.InboxNeedsYou != nil && *m.InboxNeedsYou > 0
			m.Hide = hide
			m.Hidden = hide && !m.Default && !waiting && !h.OwnsMachine(b.ID)
		}
		out = append(out, m)
	}
	pending, err := s.PendingManagerInstalls(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range pending {
		if c.ManagerID == assistantwire.AssistantID { // the built-in manager's binding code: it is in the roster already
			continue
		}
		until := c.ExpiresAt
		out = append(out, ManagerInfo{ID: c.ManagerID, Name: c.Name, Installing: &until})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Default != out[j].Default {
			return out[i].Default
		}
		if (out[i].Installing == nil) != (out[j].Installing == nil) {
			return out[i].Installing == nil
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// builtinHide: the user asked to keep the built-in manager out of the switcher (managerInfo.Hide); false when the
// store cannot say.
func (h directory[S]) builtinHide(ctx context.Context) bool {
	s, present := h.Store()
	if !present {
		return false
	}
	var hide bool
	ok, err := s.Setting(ctx, ManagerBuiltinHideKey, &hide)
	return err == nil && ok && hide
}

// ValidateFixed checks the persisted role. An identity can be enrolled after the Hub starts.
func (h directory[S]) ValidateFixed(ctx context.Context, field, id string) error {
	if id == "" {
		return nil
	}
	if !h.ValidID(id) {
		return fmt.Errorf("%s %q is not a valid manager ID", field, clip(id, 64))
	}
	s, present := h.Store()
	if !present {
		return fmt.Errorf("%s cannot be checked without the manager store", field)
	}
	ident, err := s.BusIdentityByID(ctx, id)
	if err != nil {
		return fmt.Errorf("check %s %q: %w", field, id, err)
	}
	if ident != nil && ident.Role != bus.RoleManager {
		return fmt.Errorf("%s %q requires a manager identity", field, id)
	}
	return nil
}

// NewID is an id for a manager made in the app: m- and six hex digits, not one in the roster.
func (h directory[S]) NewID(ctx context.Context) (string, error) {
	s, _ := h.Store()
	pending, err := s.PendingManagerInstalls(ctx)
	if err != nil {
		return "", err
	}
	for range 8 {
		id := "m-" + h.RandomHex(3)
		b, err := s.BusIdentityByID(ctx, id)
		if err != nil {
			return "", err
		}
		if b == nil && !slices.ContainsFunc(pending, func(c db.ManagerInstallCode) bool { return c.ManagerID == id }) {
			return id, nil // nor one made and still waiting for its install
		}
	}
	return "", errors.New("no free manager id")
}

// ByID is manager id as the roster has it (installing ones too).
func (h directory[S]) ByID(ctx context.Context, id string) (ManagerInfo, error) {
	list, err := h.List(ctx)
	if err != nil {
		return ManagerInfo{}, err
	}
	for _, m := range list {
		if m.ID == id {
			return m, nil
		}
	}
	return ManagerInfo{}, ErrNoManager
}

var ErrNoManager = errors.New("no such manager")

func (h directory[S]) AdminList(ctx context.Context, def string) ([]ManagerInfo, error) {
	if _, present := h.Store(); present {
		return h.List(ctx)
	}
	// Without a manager store, the hub knows the connected managers and the assistant it starts itself.
	const builtinID = assistantwire.AssistantID
	lang := h.Language(ctx)
	var list []ManagerInfo
	hasBuiltin := false
	for _, p := range h.Live() {
		if p.Role != bus.RoleManager {
			continue
		}
		builtin := h.Builtin(p.ID)
		hasBuiltin = hasBuiltin || builtin
		list = append(list, ManagerInfo{
			ID: p.ID, Name: i18n.ManagerDisplayName(lang, builtin, p.Name, false), Online: true,
			Default: p.ID == def, Builtin: builtin, Host: p.Host, Version: p.Version,
		})
	}
	if !hasBuiltin && h.Builtin(builtinID) {
		list = append(list, ManagerInfo{
			ID: builtinID, Name: i18n.ManagerDisplayName(lang, true, i18n.BuiltinAssistantSeedName, false), Default: builtinID == def, Builtin: true,
		})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Default != list[j].Default {
			return list[i].Default
		}
		return list[i].Name < list[j].Name
	})
	return list, nil
}

// ManagerRestart captures the connection and its capabilities together. The
// caller has released the bus lock before the restart RPC or local stop.
type ManagerRestart = managerRestart
type managerRestart struct {
	ByID                func(context.Context, string) (ManagerInfo, error)
	Connected           func(string) (string, []string, buswire.Caller)
	StartsBuiltin       func() bool
	RestartTarget       func() (context.CancelFunc, bool)
	ChildMode           string
	Offline, BusOffline error
}

func (h managerRestart) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := (ManagerDeps{ManagerByID: h.ByID, ErrNoManager: ErrNoManager}).findManager(w, r, id); !ok {
		return
	}
	deploy, caps, conn := h.Connected(id)
	if conn == nil {
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, h.Offline)
		return
	}
	receipt := assistantwire.ManagerRestartResponse{OK: true, Manager: id, Mode: deploy}
	if id == assistantwire.AssistantID && h.StartsBuiltin() && deploy == h.ChildMode {
		stop, paused := h.RestartTarget()
		switch {
		case paused:
			WriteManagerRestartPaused(w)
		case stop == nil:
			writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, h.Offline)
		default:
			writeJSON(w, receipt)
			_ = http.NewResponseController(w).Flush()
			go stop()
		}
		return
	}
	if !slices.Contains(caps, assistantwire.CapabilityManagerRestart) {
		writeManagerRestartUnsupported(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	_, err := buswire.Call(ctx, conn, assistantwire.ManagerRestartMethod, buswire.None{})
	var refused *rpc.Error
	errors.As(err, &refused)
	switch {
	case err == nil:
		writeJSON(w, receipt)
	case errors.Is(err, h.BusOffline):
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, h.Offline)
	case refused != nil && refused.Code == assistantwire.CodeNotSupervised:
		writeErrCode(w, http.StatusConflict, refused.Code, i18n.Err("hub-manager_restart.not_supervised"))
	case refused != nil && refused.Code == bus.CodeUnknownMethod:
		writeManagerRestartUnsupported(w)
	default:
		writeErr(w, http.StatusBadGateway, err)
	}
}

func WriteManagerRestartPaused(w http.ResponseWriter) {
	writeErrCode(w, http.StatusConflict, "manager_quiesced", i18n.Err("hub-selfupdate.err_quiesced"))
}

func writeManagerRestartUnsupported(w http.ResponseWriter) {
	writeErrCode(w, http.StatusConflict, "restart_unsupported", i18n.Err("hub-manager_restart.restart_unsupported"))
}
