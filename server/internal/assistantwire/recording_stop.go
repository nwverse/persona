package assistantwire

// recordingStopRoutes: the owner's Stop of a meeting through the hub, from any device (#22551,
// docs/assistant/meeting-minutes.md "Stopping a meeting from anywhere"), served by the recording module; full
// credentials only (not in extwire.RouteScopes).
var recordingStopRoutes = []string{"POST /api/v1/recordings/{id}/stop"}

func init() { Routes = append(Routes, recordingStopRoutes...) }
