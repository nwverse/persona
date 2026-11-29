package nodeproto

// SessionRoutes: the node attaches `routes` to any session row reachable through more than one Persona-side route
// (connected runtimes, Codex app-server instances, or terminal hosts) and lists those multi-route sessions in the
// computer's Doctor (#12604). A row with a single route omits `routes`, so single-route lists stay byte-identical.
const SessionRoutes = "session_routes_v1"

// SessionRouteLeases: both the node (Announced) and the devices manager (ManagerFeatures) support manager-chosen
// session write leases (#12604). The manager selects one holder route per multi-route session and names it on
// session-scoped writes (`route: {kind, id}`), and the node dispatches to that route instead of turning ambiguous
// multi-instance sessions view-only. Without this capability on either side, local routing rules stay unchanged.
const SessionRouteLeases = "session_route_leases_v1"

func init() { Announced = append(Announced, SessionRoutes, SessionRouteLeases) }
