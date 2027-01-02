package proto

// FeaturePeopleLookup advertises the people_lookup extension point's app API: GET /api/v1/people-lookup/state,
// POST /api/v1/people-lookup/resolve, POST /api/v1/people-lookup/card and the people_lookup_changed event
// (docs/extensions/extensions.md "Looking up people").
const FeaturePeopleLookup = "people_lookup"

func init() { Features = append(Features, FeaturePeopleLookup) }
