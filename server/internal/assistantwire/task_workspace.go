package assistantwire

// TaskWorkspacePath is the module's manager-local route prefix.
const TaskWorkspacePath = "/api/v1/modules/task-workspace"

func init() {
	Routes = append(Routes,
		"GET "+TaskWorkspacePath+"/board",
		"GET "+TaskWorkspacePath+"/health",
		"GET "+TaskWorkspacePath+"/capabilities",
		"GET "+TaskWorkspacePath+"/directions",
		"GET "+TaskWorkspacePath+"/directions/{id}",
		"POST "+TaskWorkspacePath+"/directions",
		"PUT "+TaskWorkspacePath+"/directions/{id}/name",
		"PUT "+TaskWorkspacePath+"/directions/{id}/notes",
		"POST "+TaskWorkspacePath+"/directions/{id}/end",
		"GET "+TaskWorkspacePath+"/repositories",
		"GET "+TaskWorkspacePath+"/repositories/{id}",
		"GET "+TaskWorkspacePath+"/repositories/providers",
		"POST "+TaskWorkspacePath+"/repositories/preview",
		"POST "+TaskWorkspacePath+"/repositories",
		"PUT "+TaskWorkspacePath+"/repositories/{id}",
		"DELETE "+TaskWorkspacePath+"/repositories/{id}",
		"POST "+TaskWorkspacePath+"/repositories/{id}/restore",
		"GET "+TaskWorkspacePath+"/workspace-profiles",
		"PUT "+TaskWorkspacePath+"/workspace-profiles",
		"GET "+TaskWorkspacePath+"/attention-prefs",
		"PUT "+TaskWorkspacePath+"/attention-prefs",
	)
}
