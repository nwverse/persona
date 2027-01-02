package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck/collect"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// selfCheckSettingsFacts adapts the root Settings value to the collector's read-only facts. A struct wrapper is
// needed because Settings already has fields with these names.
type selfCheckSettingsFacts struct{ v Settings }

func (s selfCheckSettingsFacts) Main() string                 { return s.v.Main }
func (s selfCheckSettingsFacts) MainMachineID() string        { return s.v.MainMachineID }
func (s selfCheckSettingsFacts) BackgroundSupervisor() string { return s.v.BackgroundSupervisor }
func (s selfCheckSettingsFacts) BackgroundSupervisorMachineID() string {
	return s.v.BackgroundSupervisorMachineID
}
func (s selfCheckSettingsFacts) MachineID() string        { return s.v.MachineID }
func (s selfCheckSettingsFacts) QuietHours() string       { return s.v.todosV2QuietHours() }
func (s selfCheckSettingsFacts) Location() *time.Location { return s.v.Zone.Location() }
func (s selfCheckSettingsFacts) NotesValue() *string      { return s.v.Notes }
func (s selfCheckSettingsFacts) InstructionMode() string  { return s.v.Instructions.Mode() }

// selfCheckHost is the collector's Host: the shared platform base plus the few root queries the report needs.
// It holds the Service in a field and never embeds it, so the component cannot reach the root's wider surface.
type selfCheckHost struct {
	platform.Base
	s *Service
}

func (h selfCheckHost) HubPresent() bool { return h.s.hub != nil }
func (h selfCheckHost) Settings(ctx context.Context) collect.SettingsFacts {
	return selfCheckSettingsFacts{h.s.settings(ctx)}
}
func (h selfCheckHost) SettingsLastGood(ctx context.Context) collect.SettingsFacts {
	v, _ := h.s.settingsLastGood(ctx)
	return selfCheckSettingsFacts{v}
}
func (h selfCheckHost) NodeCall(ctx context.Context, machine, method string, params, out any) error {
	return h.s.nodeCall(ctx, machine, method, params, out)
}
func (h selfCheckHost) FleetSummaries() ([]devices.Summary, bool) {
	if h.s.devs == nil {
		return nil, false
	}
	return h.s.devs.List(), true
}
func (h selfCheckHost) DeviceShown(id string) (listed, known bool) {
	sh, ok := h.s.devs.Shown(id)
	return sh.Listed, ok
}
func (h selfCheckHost) ListedSessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return h.s.listedSessions(ctx, machine)
}
func (h selfCheckHost) CanonicalMachine(id string) string { return h.s.canonical(id) }
func (h selfCheckHost) HasNode(id string) bool            { return h.s.devs != nil && h.s.devs.Has(id) }
func (h selfCheckHost) FleetMachineName(id string) (string, bool) {
	m, ok := h.s.fleetMachineByID(id, false)
	return m.Name, ok
}
func (h selfCheckHost) CardsOnChecked(ctx context.Context, day string) ([]assistantwire.CardLedgerCount, bool) {
	return h.s.cardsOnChecked(ctx, day)
}
func (h selfCheckHost) PurposeHealthSnapshots() []assistantwire.PurposeModelHealth {
	return h.s.models().PurposeHealthSnapshots()
}
func (h selfCheckHost) ModelUsageByPurpose(ctx context.Context, until time.Time, days int) (map[string]db.ModelUsage, bool, error) {
	st := h.s.models().ModelUsageStore()
	if st == nil {
		return nil, false, nil
	}
	usage, err := st.ModelUsageByPurpose(ctx, until, days)
	return usage, true, err
}
func (h selfCheckHost) RuleAudit(ctx context.Context, since, until time.Time) *assistantwire.RuleAuditSummary {
	return h.s.rulebooks().AuditSummary(ctx, since, until)
}
func (h selfCheckHost) CurrentLeaders(ctx context.Context, cfg collect.SettingsFacts) ([]string, map[string]string) {
	return h.s.currentLeaders(ctx, h.rootSettings(cfg))
}
func (h selfCheckHost) CurrentLeadersNamed(ctx context.Context, cfg collect.SettingsFacts, names map[string]string, ok bool) ([]string, map[string]string) {
	return h.s.currentLeadersNamed(ctx, h.rootSettings(cfg), names, ok)
}
func (h selfCheckHost) InactiveDirectionLeaders(ctx context.Context, ids []string) ([]string, error) {
	return h.s.inactiveDirectionLeaders(ctx, ids)
}
func (h selfCheckHost) DirectionSnapshot(ctx context.Context, id string) (direction.Direction, bool, bool) {
	return h.s.directions().Snapshot(ctx, id)
}
func (h selfCheckHost) DirectionMachine(ctx context.Context, cfg collect.SettingsFacts, id string) string {
	return h.s.directionMachine(ctx, h.rootSettings(cfg), id)
}
func (h selfCheckHost) EffectiveBoardMachine(id string) string { return h.s.effectiveBoardMachine(id) }
func (h selfCheckHost) KnowledgeEngine(ctx context.Context) (*kb.Engine, error) {
	if h.s.knowledge == nil {
		return nil, nil
	}
	return h.s.knowledge.Get(ctx)
}
func (h selfCheckHost) OutboundOptions(ctx context.Context, channel, target string) []assistantwire.InboxOutboundOption {
	return h.s.prepareOutboundOptions(ctx, channel, target, parsedOutboundMessage{}, "bot")
}
func (h selfCheckHost) AutopullStatus(ctx context.Context, until time.Time) *assistantwire.SelfCheckAutopullStatus {
	return h.s.collectSelfCheckAutopullStatus(ctx, until)
}
func (h selfCheckHost) ReviewTarget(ctx context.Context) assistantwire.AutoReviewTarget {
	return h.s.autoReviewConfigTarget(ctx)
}
func (h selfCheckHost) ReviewConfig(ctx context.Context) assistantwire.ReviewConfig {
	return h.s.reviewConfig(ctx)
}
func (h selfCheckHost) AssistantNotes(ctx context.Context) string { return h.s.notes(ctx) }

// rootSettings recovers the exact Settings snapshot the collector was given. Only the root's own facts value
// carries it; test facts fall back to the routing fields they expose. The frozen Leaders field is read inside the
// existing direction-tree code, never by this adapter.
func (h selfCheckHost) rootSettings(cfg collect.SettingsFacts) Settings {
	if v, ok := cfg.(selfCheckSettingsFacts); ok {
		return v.v
	}
	return Settings{
		Main:                          cfg.Main(),
		MainMachineID:                 cfg.MainMachineID(),
		BackgroundSupervisor:          cfg.BackgroundSupervisor(),
		BackgroundSupervisorMachineID: cfg.BackgroundSupervisorMachineID(),
		MachineID:                     cfg.MachineID(),
	}
}

// selfCheckTodos adapts the root task ledger to the collector's read port.
type selfCheckTodos struct{ s *Service }

func (t selfCheckTodos) Load(ctx context.Context) error {
	if t.s.hub == nil {
		_, err := t.s.loadTodoInventory(ctx)
		return err
	}
	return t.s.ensureTodosLoaded(ctx)
}
func (t selfCheckTodos) Stalled() []collect.StalledTodo {
	rows, _ := t.s.book().StalledRows()
	out := make([]collect.StalledTodo, len(rows))
	for i, r := range rows {
		out[i] = collect.NewStalledTodo(r.ID, r.Title, r.State, r.Since)
	}
	return out
}
func (t selfCheckTodos) ReviewsEndedIn(since, until time.Time) []todobook.AutoReview {
	return t.s.book().ReviewsEndedIn(since, until)
}
func (t selfCheckTodos) EfficiencySamples(since, until time.Time) []collect.EfficiencyEntry {
	rows := t.s.book().EfficiencyRows(since, until)
	out := make([]collect.EfficiencyEntry, len(rows))
	for i, r := range rows {
		out[i] = collect.NewEfficiencyEntry(r.TodoID, r.Sample, r.ReadPRs)
	}
	return out
}
func (t selfCheckTodos) UnattendedCounts(ctx context.Context) (total, unassigned int) {
	rows := t.s.book().UnattendedHandedOut()
	cfg := selfCheckSettings(t.s, ctx)
	ownerless, _ := unattendedOwnerless(rows, cfg)
	return len(rows), len(ownerless)
}

// selfCheckSettings mirrors the resolved settings the self-check reads: the hub's current settings when connected,
// otherwise the last known-good local copy.
func selfCheckSettings(s *Service, ctx context.Context) Settings {
	if s.hub != nil {
		return s.settings(ctx)
	}
	v, _ := s.settingsLastGood(ctx)
	return v
}

// selfCheck is the assembled collector: one per call, holding no state of its own.
func (s *Service) selfCheck() *collect.Component {
	h := selfCheckHost{Base: s, s: s}
	return collect.New(h, h, h, h, selfCheckTodos{s: s})
}

// selfCheckRoutes registers GET /api/v1/assistant/self-check (full credentials only).
func (s *Service) selfCheckRoutes() {
	s.handle("GET /api/v1/assistant/self-check", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		hours, ok := collect.ParseHours(r.URL.Query().Get("hours"))
		if !ok {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-north_star.bad_query"))
			return
		}
		var lang i18n.Lang
		if rawLang := r.URL.Query().Get("lang"); rawLang != "" {
			lang = i18n.Match(rawLang)
		}
		c := s.selfCheck()
		if lang == "" && s.hub != nil {
			lang = s.models().RequestCtxLang(r.Context())
		}
		rep := c.At(r.Context(), time.Now(), c.SettingsLocation(r.Context()), lang, hours)
		apierr.WriteJSON(w, rep)
	})
}
