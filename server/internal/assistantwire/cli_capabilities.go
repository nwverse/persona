package assistantwire

// CLIEngine identifies the tool catalog a launcher uses.
type CLIEngine string

const (
	CLIClaude CLIEngine = "claude"
	CLICodex  CLIEngine = "codex"
	CLIAgy    CLIEngine = "agy"
)

type CLIToolCategory string

const (
	CLIToolExecution    CLIToolCategory = "execution"
	CLIToolFiles        CLIToolCategory = "files"
	CLIToolSearch       CLIToolCategory = "search"
	CLIToolWeb          CLIToolCategory = "web"
	CLIToolCoordination CLIToolCategory = "coordination"
)

type CLIBuiltinTool struct {
	Name        string          `json:"name"`
	Category    CLIToolCategory `json:"category"`
	Description string          `json:"description,omitempty"`
}

type cliToolGroup struct {
	category CLIToolCategory
	names    []string
}

// CLIBuiltins names the documented tools represented in both the local inventory and the usage report.
func CLIBuiltins(engine CLIEngine) []CLIBuiltinTool {
	var groups []cliToolGroup
	switch engine {
	case CLIClaude:
		groups = []cliToolGroup{
			{CLIToolExecution, []string{"Bash", "PowerShell"}},
			{CLIToolFiles, []string{"Read", "Edit", "Write", "NotebookEdit"}},
			{CLIToolSearch, []string{"Grep", "Glob"}},
			{CLIToolWeb, []string{"WebFetch", "WebSearch"}},
			{CLIToolCoordination, []string{"Agent", "AskUserQuestion"}},
		}
	case CLICodex:
		groups = []cliToolGroup{
			{CLIToolExecution, []string{"exec_command", "write_stdin"}},
			{CLIToolFiles, []string{"apply_patch", "view_image"}},
			{CLIToolWeb, []string{"web_search"}},
			{CLIToolCoordination, []string{"spawn_agent", "send_input", "wait_agent", "resume_agent", "close_agent", "update_plan", "request_user_input"}},
		}
	case CLIAgy:
		groups = []cliToolGroup{
			{CLIToolExecution, []string{"run_command"}},
			{CLIToolFiles, []string{"read_file", "edit_file", "write_file", "notebook_edit"}},
			{CLIToolSearch, []string{"grep_search", "find_by_name"}},
			{CLIToolWeb, []string{"search_web", "read_url_content"}},
			{CLIToolCoordination, []string{"invoke_subagent", "ask_question"}},
		}
	}
	var out []CLIBuiltinTool
	for _, group := range groups {
		for _, name := range group.names {
			out = append(out, CLIBuiltinTool{Name: name, Category: group.category})
		}
	}
	return out
}
