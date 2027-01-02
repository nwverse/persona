// Package trackapi is the tracks and track kinds API (#13472, docs/assistant/health.md "Tracks and kinds"): the list
// of the tracks and of the kinds, the creation and the change of a track or a kind by the user (a full-access client)
// or an extension granted the spaces scope, a space's supervisor (PUT and DELETE, through supervisionstore), and a new
// track's rhythms, which become its scheduled tasks once, when it is created. It moved out of the root package as one
// component (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only
// through its Host, and the root reaches it only through its exported names. The registry cache stays in the root
// (track_registry.go), while stateless kind/track validation and config normalization live here (rules.go).
//
//persona:layer application
package trackapi

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the tracks API takes from the rest of the assistant (docs/server/architecture.md "The assistant root
// package"): the routes, the platform.Base methods it uses (Store, Logf, Location), named here rather than embedding
// the whole base, the registry's tracks and kinds as it reads them, and the supervisors. The root's tracks_api.go
// implements it.
type Host interface {
	// Handle binds an HTTP route on the assistant's mux.
	Handle(pattern string, fn http.HandlerFunc)
	// Store is the assistant's durable state; nil when it runs without a database (platform.Base's).
	Store() platform.Store
	// Logf writes to the assistant's log (platform.Base's).
	Logf(format string, args ...any)
	// Location is the user's time zone (platform.Base's).
	Location(ctx context.Context) *time.Location

	// Tracks are the registered tracks, archived ones included, the built-in ones first.
	Tracks(ctx context.Context) []Track
	// Track is registered track slug, archived or not; false for "" and for a slug no track has.
	Track(ctx context.Context, slug string) (Track, bool)
	// Kinds are the kinds: the built-in ones, then the user's (disabled ones included).
	Kinds(ctx context.Context) []Kind
	// TracksChanged drops what the assistant read of the registry, so the next lookup reads it again.
	// Pass the committed track slug or kind slug to wake affected readers.
	// Failed writes and cache-only invalidations pass two empty strings.
	TracksChanged(slug, kind string)
	// PrepareTrackSoon prepares track slug's directory on the assistant's computer, in the background.
	PrepareTrackSoon(slug string)

	// Supervisors are the supervisors' directory a space's supervisor is set in.
	Supervisors(ctx context.Context) supervisionstore.Directory
}

// Track is a registered track as the tracks API reads it: each field as the registry has it, nil slices left nil.
type Track interface {
	// Supervisor is the id of the conversation that supervises the space; "" when none does.
	Supervisor() string
	Slug() string
	Kind() string
	Title() string
	Icon() string
	Description() string
	// DefaultCategories are the information categories everything produced in the track carries at least.
	DefaultCategories() []string
	Template() string
	Builtin() bool
	Archived() bool
	// ArchivedAt is when it was archived (nil: it is not).
	ArchivedAt() *time.Time
	Revision() int64
	// Config is the track's effective config: its kind's, with what the track sets.
	Config() assistantwire.TrackKindConfig
	// Override is what the track sets apart from its kind (config_override), as stored.
	Override() []byte
}

// Kind is a track kind as the tracks API reads it.
type Kind interface {
	Slug() string
	Title() string
	Config() assistantwire.TrackKindConfig
	Builtin() bool
	// Extension marks a kind an extension contributes: like a built-in one, it is not changed through this API.
	Extension() bool
	Revision() int64
	// Disabled says why the kind is not enabled ("" when it is).
	Disabled() string
}

// spaceBindingKind is implemented by verified extension kinds. The installation generation is copied onto the new
// track once; request JSON cannot supply or change it.
type spaceBindingKind interface {
	SpaceBinding() (extension, installation string, ok bool)
}

// MessageHost is the explicit collaborator contract for reading and sending space conversation messages.
type MessageHost interface {
	TrackConversation(r *http.Request) (proto.Session, bool)
	TrackMessageItems(ctx context.Context, c proto.Session, limit int) ([]proto.Item, error)
	SendTrackMessage(ctx context.Context, c proto.Session, text, op string) error
}

// Option configures explicit collaborator ports on a Component.
type Option func(*Component)

// WithMessages wires the space conversation message collaborator port.
func WithMessages(messages MessageHost) Option {
	return func(c *Component) { c.messages = messages }
}

// WithSchedule wires the schedule collaborator used to materialize a new track's rhythms.
func WithSchedule(fn func() *schedule.Component) Option {
	return func(c *Component) { c.schedule = fn }
}

// WithManagerID sets the assistant manager ID used to compute new tracks' default relative directories.
func WithManagerID(id string) Option {
	return func(c *Component) { c.managerID = id }
}

// Component is the tracks API on a Host. It keeps no mutable state of its own: the root makes one when it binds the routes.
type Component struct {
	host      Host
	messages  MessageHost
	schedule  func() *schedule.Component
	managerID string
}

// New is the tracks API on h with any explicit collaborator options.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
