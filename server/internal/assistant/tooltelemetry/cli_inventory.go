package tooltelemetry

import (
	"context"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// CLIInventoryRoute exposes the node's redacted scan after the manager resolves the target from owned sessions.
func CLIInventoryRoute(handle func(string, http.HandlerFunc), inventory func(context.Context, string, string, string) assistantwire.CLICapabilities) {
	handle(assistantwire.RouteCLICapabilities, ownerOnly(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(assistantwire.ExtensionHeader) != "" {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-capabilities.owner_only"))
			return
		}
		ctx, query := r.Context(), r.URL.Query()
		launcher := strings.TrimSpace(query.Get("launcher"))
		if len(launcher) > 255 || strings.ContainsAny(launcher, "\x00\r\n") {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("cli-capabilities.invalid_launcher"))
			return
		}
		out := inventory(ctx, query.Get("machine_id"), query.Get("session_id"), launcher)
		lang := i18n.From(ctx)
		out.StatusText = i18n.T(lang, "cli-capabilities.status_"+string(out.Status))
		for i, tool := range out.Tools {
			out.Tools[i].Description = i18n.T(lang, "cli-capabilities.tool_"+cliDescriptionKey(tool.Name))
		}
		apierr.WriteJSON(w, out)
	}))
}

// UnavailableCLIInventory still answers the built-in list for a named engine when the computer cannot be read.
func UnavailableCLIInventory(launcher string, status assistantwire.CLICapabilitiesStatus) assistantwire.CLICapabilities {
	engine := assistantwire.EngineForCLIName(launcher)
	tools := assistantwire.CLIBuiltins(engine)
	if tools == nil {
		tools = []assistantwire.CLIBuiltinTool{}
	}
	return assistantwire.CLICapabilities{Launcher: launcher, Engine: engine, Status: status, Tools: tools,
		Servers: []assistantwire.LocalMCPServer{}, Files: []assistantwire.CLIConfigFile{}}
}

func cliDescriptionKey(name string) string {
	switch name {
	case "Bash", "PowerShell", "exec_command", "run_command":
		return "command"
	case "Read", "read_file":
		return "read"
	case "Edit", "edit_file":
		return "edit"
	case "Write", "write_file":
		return "write"
	case "NotebookEdit", "notebook_edit":
		return "notebook"
	case "Grep", "grep_search":
		return "grep"
	case "Glob", "find_by_name":
		return "find"
	case "WebSearch", "web_search", "search_web":
		return "search_web"
	case "WebFetch", "read_url_content":
		return "fetch"
	case "Agent", "spawn_agent", "invoke_subagent":
		return "spawn_agent"
	case "AskUserQuestion", "request_user_input", "ask_question":
		return "question"
	default:
		return name
	}
}
