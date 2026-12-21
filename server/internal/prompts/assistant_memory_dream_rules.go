package prompts

// RenderMemoryDreamRules asks the background pass to induce structured rulebook candidates from the owner's
// explicit corrections. It lives in its own file so assistant.go takes no new top-level name (central-lists guard).
func RenderMemoryDreamRules() string { return render("assistant/memory_dream_rules", nil) }
