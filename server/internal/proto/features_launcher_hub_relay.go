package proto

// FeatureLauncherHubRelay advertises opt-in hub-relayed model gateway routing for a Persona-managed provider or
// execution channel: hub_relay and hub_relay_machines on POST / PUT /api/v1/launchers and PUT /api/v1/execution/channels
// (docs/integrations/launchers.md "Hub-relayed model gateways"). An older hub ignores unknown fields, so clients offer
// the hub relay controls only when the hub lists this flag.
const FeatureLauncherHubRelay = "launcher_hub_relay"

func init() { Features = append(Features, FeatureLauncherHubRelay) }
