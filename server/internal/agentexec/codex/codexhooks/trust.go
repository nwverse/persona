package codexhooks

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
)

// HooksListEntry is one entry of Codex 0.172's hooks/list "data": cwd, command
// metadata, and path/message errors/warnings.
type HooksListEntry struct {
	Cwd      string                           `json:"cwd"`
	Hooks    []json.RawMessage                `json:"hooks"`
	Errors   []struct{ Path, Message string } `json:"errors"`
	Warnings []string                         `json:"warnings"`
}

// realPath resolves symlinks as far as they exist, matching the node package's
// realPath (a nil codexListPass evaluates via filepath.EvalSymlinks).
func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

// TrustIssues returns the doctor findings for the hooks/list entries of one
// Codex home. installed says Persona's hooks.json was present and validated.
func TrustIssues(entries []HooksListEntry, home string, lang i18n.Lang, installed bool) []string {
	var issues []string
	found := false
	path := filepath.Join(home, "hooks.json")
	for _, entry := range entries {
		persona := false
		for _, raw := range entry.Hooks {
			if !IsPersonaHook(raw) {
				continue
			}
			persona, found = true, true
			var hook struct {
				EventName, TrustStatus, HandlerType string
				Async, Enabled                      bool
				TimeoutSec                          int
			}
			_ = json.Unmarshal(raw, &hook)
			if hook.TrustStatus != "trusted" && hook.TrustStatus != "managed" {
				issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_trust", i18n.Args{"path": path, "status": hook.TrustStatus}))
			}
			if !hook.Enabled || !hook.Async || hook.HandlerType != "command" || hook.TimeoutSec <= 0 || hook.TimeoutSec > 5 ||
				strings.EqualFold(hook.EventName, "PermissionRequest") {
				issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_unsafe", i18n.Args{"path": path}))
			}
		}
		for _, err := range entry.Errors {
			errorPath := err.Path
			if !filepath.IsAbs(errorPath) {
				errorPath = filepath.Join(home, errorPath)
			}
			if realPath(errorPath) == realPath(path) || err.Path == "" && persona {
				issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_load_error", i18n.Args{"path": path}))
			}
		}
		if persona && len(entry.Warnings) > 0 {
			issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_load_error", i18n.Args{"path": path}))
		}
	}
	if installed && !found {
		issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_not_loaded", i18n.Args{"path": path}))
	}
	return issues
}
