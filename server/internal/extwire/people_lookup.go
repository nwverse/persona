package extwire

// PeopleLookupEventType names the events of the people_lookup extension point (docs/extensions/extensions.md
// "Looking up people").
type PeopleLookupEventType string

// EventPeopleLookupChanged tells the apps to read GET /api/v1/people-lookup/state again and drop cached misses:
// a people_lookup provider was installed, removed, enabled, disabled, or its contribution switched.
const EventPeopleLookupChanged PeopleLookupEventType = "people_lookup_changed"

// PeopleLookupChanged is the people_lookup_changed event the manager broadcasts; on the wire
// {"type":"people_lookup_changed"}.
type PeopleLookupChanged struct {
	Type PeopleLookupEventType `json:"type"`
}
