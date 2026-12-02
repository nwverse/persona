package assistantwire

const (
	ModulesPath     = "/api/v1/assistant/modules"
	RouteGetModules = "GET " + ModulesPath
	RoutePutModules = "PUT " + ModulesPath
)

func init() { Routes = append(Routes, RouteGetModules, RoutePutModules) }

// ModuleSwitchUpdate sets one module's saved switch. Enabled is required.
type ModuleSwitchUpdate struct {
	Module  string `json:"module"`
	Enabled *bool  `json:"enabled"`
}

// ModuleSwitchView is the saved switch and the built-in modules in the running manager.
type ModuleSwitchView struct {
	Enabled         []string `json:"enabled"`
	Disabled        []string `json:"disabled"`
	OptIn           []string `json:"opt_in"`
	Loaded          []string `json:"loaded"`
	RestartRequired bool     `json:"restart_required"`
}
