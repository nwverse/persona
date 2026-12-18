package dispatchcontrol

// PlanStarted is the only plan state whose saved tasks may dispatch.
const PlanStarted = "started"

// SavedPlanTask is the task row the started plan stored at the task's index.
type SavedPlanTask struct {
	TodoID   string
	TaskType string
}

// PlanKind resolves the dispatch kind of one plan task from the saved plan
// row. Any mismatch, missing row or unknown family yields "unknown".
func PlanKind(state, planID, taskPlanID string, index int, taskID, taskType string, saved *SavedPlanTask) string {
	if saved == nil || state != PlanStarted || planID == "" || planID != taskPlanID || index < 0 {
		return "unknown"
	}
	if taskID == "" || saved.TodoID != taskID || saved.TaskType != taskType {
		return "unknown"
	}
	switch saved.TaskType {
	case "architecture", "complex_plan", "plan", "research", "development", "frontend", "review", "visual", "diagnose":
		return saved.TaskType
	}
	return "unknown"
}

// PlanLocked reports whether the start already carries an explicit placement,
// model, launcher, effort, channel, runtime, pool or role pipeline: such a
// snapshot cannot be reshaped by dispatch routes.
func PlanLocked(model, launcher, effort, channel, runtime, pool string, rolePipeline bool) bool {
	return model != "" || launcher != "" || effort != "" || channel != "" || runtime != "" || pool != "" || rolePipeline
}
