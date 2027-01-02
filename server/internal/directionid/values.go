package directionid

// ID is the id a direction keeps from its creation on. The zero ID is no direction: ParseID returns it for empty text.
// It is no conversation's id, though the two are often spelled alike: a direction is first named after the conversation
// that leads it, and keeps the name when another one does. Nothing is sent to an ID, and no caller is checked against it.
type ID struct{ id string }

// ParseID is the id raw names; empty text is the zero ID.
func ParseID(raw string) ID { return ID{id: raw} }

// Wire is the id as the wire carries it. Adapters only.
func (i ID) Wire() string { return i.id }
