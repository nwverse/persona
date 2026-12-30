// Package weekly runs the weekly topic tidy and owns the settings shared with the daily pass.
//
//persona:layer application
package weekly

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is the part of the knowledge component's existing host the pass uses.
type Host interface {
	Store() platform.Store
	Hello(context.Context) assistantwire.Hello
	Call(context.Context, string, string, any, any) error
	Sessions(context.Context, string) ([]proto.Session, error)
	Device(context.Context, string) (assistantwire.Device, bool)
	Logf(string, ...any)
	Owner(context.Context) string
	OwnerLanguage() i18n.Lang
	SavedZone(context.Context) (*time.Location, bool)
}

// Pass binds a component's shared control to its host. Only the lane owns Runs.
type Pass struct {
	host      Host
	control   *Control
	route     func(string, http.HandlerFunc)
	full      func(*http.Request) bool
	bodyError func(http.ResponseWriter, error, error)
	kbKick    func()
}

func (k *Control) Bind(host Host) *Pass { return &Pass{host: host, control: k} }

// Register uses the component's normal route and permission checks.
func (c *Pass) Register(route func(string, http.HandlerFunc), full func(*http.Request) bool, bodyError func(http.ResponseWriter, error, error), kick func()) {
	c.route, c.full, c.bodyError, c.kbKick = route, full, bodyError, kick
	c.register()
}

// Runs caches the weekly document across ticks. The zero value loads it on the first tick.
type Runs struct {
	weekly   *organizeWeekly
	now      func() time.Time
	organize func(*kb.Engine, string, kb.TopicOrganize, time.Time) (kb.TopicOrganizeResult, error)
}

// Prepare binds the lane clock and optional organizing call for this tick.
func (r *Runs) Prepare(now func() time.Time, organize func(*kb.Engine, string, kb.TopicOrganize, time.Time) (kb.TopicOrganizeResult, error)) {
	r.now, r.organize = now, organize
}

// Settings is a snapshot shared by the two passes for one tick.
type Settings struct{ doc kbOrganizingDoc }

func (c *Pass) Settings() Settings  { return Settings{c.current()} }
func (s Settings) Enabled() bool    { return s.doc.Enabled }
func (s Settings) DailyTopics() int { return s.doc.topics() }
func (s Settings) DailyCalls() int  { return s.doc.calls() }

// Stop stops a round when organizing or topics have been switched off.
func (c *Pass) Stop(ctx context.Context, r *Runs) bool { return c.organizeWeeklyStop(ctx, r) }

// Step advances an existing round before the daily pass gets a turn.
func (c *Pass) Step(ctx context.Context, e *kb.Engine, r *Runs, set Settings) (bool, bool) {
	return c.organizeWeeklyStep(ctx, e, r, set.doc)
}

// Begin checks the schedule after the daily pass has had its turn.
func (c *Pass) Begin(ctx context.Context, e *kb.Engine, r *Runs, set Settings, daily func(time.Time) bool, topics func() bool) bool {
	return c.organizeWeeklyBegin(ctx, e, r, set.doc, daily, topics)
}

// NewControl sets the route clock before registration. A zero Control uses the system clock.
func NewControl(clock func() time.Time) Control { return Control{clock: clock} }

// WeeklyOn includes the master switch and the optional weekly override.
func (s Settings) WeeklyOn() bool { return s.doc.weeklyOn() }

// WeeklyLimits reports the effective limits for the selected round.
func (s Settings) WeeklyLimits(first bool) organizeWeeklyLimits { return s.doc.weeklyLimits(first) }
