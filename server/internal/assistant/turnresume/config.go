package turnresume

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// turnConfigFromParams extracts only the whitelisted execution fields the
// node needs to resume a turn. It never stores message text, session ids,
// credentials, paths or authorization. The exec and orchestrator values are
// copied so later mutation of the caller's params cannot change the snapshot.
func turnConfigFromParams(params map[string]any) db.TurnExecutionConfig {
	var config db.TurnExecutionConfig
	if params == nil {
		return config
	}
	config.Launcher, _ = params["launcher"].(string)
	if model, ok := params["model"].(string); ok {
		config.Model = &model
	}
	if effort, ok := params["effort"].(string); ok {
		config.Effort = &effort
	}
	config.PermissionMode, _ = params["permission_mode"].(string)
	config.DefaultPermissionMode, _ = params[assistantwire.DefaultPermissionModeParam].(string)
	if explicit, _ := params[assistantwire.PermissionModeExplicitParam].(bool); explicit {
		config.PermissionModeExplicit = true
	}
	config.ModelFingerprint, _ = params["model_fingerprint"].(string)
	config.ProcFingerprint, _ = params["proc_fingerprint"].(string)
	if turn, ok := params["exec"].(proto.ExecTurn); ok {
		exec := turn
		config.Exec = &exec
	}
	switch orchestrator := params["orchestrator"].(type) {
	case *proto.OrchestratorConfig:
		if orchestrator != nil {
			copy := *orchestrator
			config.Orchestrator = &copy
		}
	case proto.OrchestratorConfig:
		copy := orchestrator
		config.Orchestrator = &copy
	}
	return config
}

// completeTurnConfig fills a turn snapshot from the active segment only when
// the turn itself carried no execution binding. A turn that already named a
// launcher/model/effort keeps its missing fields as missing; filling them one
// by one from the segment would combine a temporary fallback launcher with the
// old segment model. Permission modes are inherited from the segment only when
// the turn carried neither an explicit nor a default mode. It reads no current
// default model and never writes the segment.
func completeTurnConfig(config db.TurnExecutionConfig, active logwire.Segment) db.TurnExecutionConfig {
	if config.Launcher == "" && config.Model == nil && config.Effort == nil {
		config.Launcher = active.Launcher
		if config.Model == nil && active.Model != "" {
			model := active.Model
			config.Model = &model
		}
		if config.Effort == nil && active.Effort != "" {
			effort := active.Effort
			config.Effort = &effort
		}
	}
	if config.PermissionMode == "" && config.DefaultPermissionMode == "" && active.PermissionMode != "" {
		config.PermissionMode = active.PermissionMode
	}
	return config
}

// putTurnConfig writes the snapshot back into a resume send's params. A
// present pointer, including one pointing at an empty string, is emitted as
// is; absent fields stay absent so the normal send path keeps its semantics.
func putTurnConfig(params map[string]any, config db.TurnExecutionConfig) {
	if params == nil {
		return
	}
	if config.Launcher != "" {
		params["launcher"] = config.Launcher
	}
	if config.Model != nil {
		params["model"] = *config.Model
	}
	if config.Effort != nil {
		params["effort"] = *config.Effort
	}
	if config.PermissionMode != "" {
		params["permission_mode"] = config.PermissionMode
	}
	if config.DefaultPermissionMode != "" {
		params[assistantwire.DefaultPermissionModeParam] = config.DefaultPermissionMode
	}
	if config.PermissionModeExplicit {
		params[assistantwire.PermissionModeExplicitParam] = true
	}
	if config.ModelFingerprint != "" {
		params["model_fingerprint"] = config.ModelFingerprint
	}
	if config.ProcFingerprint != "" {
		params["proc_fingerprint"] = config.ProcFingerprint
	}
	if config.Exec != nil {
		params["exec"] = *config.Exec
	}
	if config.Orchestrator != nil {
		params["orchestrator"] = config.Orchestrator
	}
}
