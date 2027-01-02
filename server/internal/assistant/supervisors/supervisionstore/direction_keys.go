package supervisionstore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/directionid"
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
)

// What is kept by direction is stored under the id the direction keeps, and shown under the conversation that leads it
// now. The same text can be both, for two directions: x handed its direction to y and leads another since. So each
// method here takes one of the two, never either: Fixed, Led and Current what a caller named; Shown and Filed a stored
// key. None reads anything: a request reads the identities once and hands these methods on.

// Fixed is the key to store what a caller names id under. An id that names no direction (the main conversation, a name
// written by hand) is its own key.
func (i Identities) Fixed(id string) string {
	if d := i.Of(id); d != direction("") {
		return directionidadapt.Store(d).ID
	}
	return id
}

// Led is the key of the direction conversation itself leads or led last, for what a conversation may do. It is empty for
// one that handed its direction over and leads none since, which Fixed would take for the direction named after it, and
// the conversation's own id for one that never led any.
func (i Identities) Led(conversation string) string {
	if d := i.held(conversation); d != direction("") {
		return directionidadapt.Store(d).ID
	}
	if i.known(conversation) {
		return ""
	}
	return conversation
}

// Current is the conversation that leads what a caller names id now; id itself when it names no direction. It is false
// when no conversation stands for that direction any more.
func (i Identities) Current(id string) (conversation string, ok bool) { return i.Shown(i.Fixed(id)) }

// Shown is a stored setting's key as its owner reads it. It is false for a key that must not be shown, as saving it
// again would write the setting of another direction: a direction whose last lead leads another now, and the id an older
// manager wrote for a conversation that leads under another key.
func (i Identities) Shown(key string) (conversation string, ok bool) {
	if i.known(key) {
		return i.shown(key)
	}
	if i.held(key) != direction("") {
		return "", false
	}
	return key, true
}

// StoredID is the direction a stored key names. The id a direction keeps comes first, whatever that text leads as a
// conversation since; anything else is the conversation an older manager wrote. No direction when it is neither.
func (i Identities) StoredID(key string) directionid.ID {
	if i.known(key) {
		return direction(key)
	}
	return i.held(key)
}

// Stored is StoredID as a key: itself when it names no direction.
func (i Identities) Stored(key string) string {
	if d := i.StoredID(key); d != direction("") {
		return directionidadapt.Store(d).ID
	}
	return key
}

// Filed is the conversation that leads the direction one stored record belongs to. Unlike Shown it takes an older
// manager's key for what it meant: a record of its own takes nothing from another's.
func (i Identities) Filed(key string) (conversation string, ok bool) { return i.Shown(i.Stored(key)) }

// Known: a caller names a direction by id.
func (i Identities) Known(id string) bool { return i.Of(id) != direction("") }

// DirectionKeys are Identities to a component that only takes in what callers name and gives out what it stored.
type DirectionKeys interface {
	Fixed(id string) string
	Filed(key string) (conversation string, ok bool)
	Stored(key string) string
	Known(id string) bool
}

// shown is Lead without the last lead of a direction none leads: that conversation now stands for another.
func (i Identities) shown(key string) (string, bool) {
	if conversation, ok := i.Lead(direction(key)); ok {
		return conversation, true
	}
	return "", false
}

func (i Identities) known(key string) bool {
	_, known := i.lead[direction(key)]
	return known
}

// Fixed is Identities.Fixed of one id, read for it alone.
func (d Directory) Fixed(ctx context.Context, id string) (string, error) {
	ids, err := d.Identities(ctx, nil)
	if err != nil {
		return "", err
	}
	return ids.Fixed(id), nil
}

// Filed is Identities.Filed of one key, read for it alone. Unread it is logged, and the key stands for itself.
func (d Directory) Filed(ctx context.Context, key string, logf func(string, ...any)) string {
	if key == "" {
		return ""
	}
	ids, err := d.Identities(ctx, nil)
	if err != nil {
		logf("the lead of direction %s: %v", key, err)
		return key
	}
	conversation, _ := ids.Filed(key)
	return conversation
}

// ReadIdentities reads them from the seats of store, for a component that holds the store and no Directory. A store
// without seats has no direction that changed hands: every key stands for itself.
func ReadIdentities(ctx context.Context, store any) (Identities, error) {
	seats, ok := store.(interface {
		Transaction(context.Context, func(pgx.Tx) error) error
	})
	if !ok {
		return Identities{}, nil
	}
	return readTransaction(ctx, seats.Transaction)
}

func readTransaction(ctx context.Context, transaction func(context.Context, func(pgx.Tx) error) error) (ids Identities, err error) {
	var invalid error
	if err := transaction(ctx, func(tx pgx.Tx) (err error) {
		ids, invalid, err = readIdentities(ctx, tx)
		return err
	}); err != nil {
		return Identities{}, err
	}
	return ids, invalid
}
