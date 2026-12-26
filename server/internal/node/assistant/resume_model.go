package assistant

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ClaudeModelVars returns the environment variable names that cause Claude Code
// to run an explicit model instead of the resumed session's previous model.
func ClaudeModelVars() []string {
	return []string{
		"ANTHROPIC_MODEL",
		"ANTHROPIC_DEFAULT_FABLE_MODEL",
		"ANTHROPIC_DEFAULT_OPUS_MODEL",
		"ANTHROPIC_DEFAULT_SONNET_MODEL",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL",
	}
}

// HasExplicitModelArg reports whether args already pass a Claude model flag
// (-m, --model, or --model=...).
func HasExplicitModelArg(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		return a == "-m" || a == "--model" || strings.HasPrefix(a, "--model=")
	})
}

// ResumeSettingsFiles returns Claude settings paths in highest-precedence-first
// order: managed drop-ins (reverse alphabetical), managed settings files,
// --settings, project local and shared settings, and user settings.
func ResumeSettingsFiles(managedDirs, managedFiles []string, settings, cwd, configDir string) []string {
	var files []string
	for _, d := range managedDirs {
		if ents, err := os.ReadDir(d); err == nil {
			var dropIns []string
			for _, e := range ents {
				if name := e.Name(); !e.IsDir() && strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
					dropIns = append(dropIns, filepath.Join(d, name))
				}
			}
			slices.Sort(dropIns)
			slices.Reverse(dropIns)
			files = append(files, dropIns...)
		}
	}
	files = append(files, managedFiles...)
	if settings != "" {
		files = append(files, settings)
	}
	if cwd != "" {
		files = append(files, filepath.Join(cwd, ".claude", "settings.local.json"), filepath.Join(cwd, ".claude", "settings.json"))
	}
	if configDir != "" {
		files = append(files, filepath.Join(configDir, "settings.json"))
	}
	return files
}

// ResumeModelInput holds the probe and settings inputs for ResolveResumeModel.
type ResumeModelInput struct {
	agent        string
	args         []string
	env          map[string]string
	shell        map[string]string
	unset        []string
	cwd          string
	home         string
	settings     string
	configDir    string
	managedDirs  []string
	managedFiles []string
}

// NewResumeModelInput builds a ResumeModelInput value.
func NewResumeModelInput(
	agent string,
	args []string,
	env, shell map[string]string,
	unset []string,
	cwd, home, settings, configDir string,
	managedDirs, managedFiles []string,
) ResumeModelInput {
	return ResumeModelInput{
		agent:        agent,
		args:         args,
		env:          env,
		shell:        shell,
		unset:        unset,
		cwd:          cwd,
		home:         home,
		settings:     settings,
		configDir:    configDir,
		managedDirs:  managedDirs,
		managedFiles: managedFiles,
	}
}

// ResolveResumeModel determines the --model argument for resuming a Claude
// assistant session with no configured model. It returns ("", false) when the
// launcher cannot be inspected or names an invalid model ID, ("", true) when
// the launcher or effective environment already pins a model, and otherwise
// the highest-precedence settings model or "default".
func ResolveResumeModel(in ResumeModelInput, readSettings func(path string) (map[string]any, error)) (string, bool) {
	if in.agent != "claude" || in.shell == nil {
		return "", false
	}
	if HasExplicitModelArg(in.args) {
		return "", true
	}
	configDir := proto.ExpandHome(in.configDir, in.home)
	files := ResumeSettingsFiles(in.managedDirs, in.managedFiles, in.settings, in.cwd, configDir)
	// Resolve env highest-precedence first so settings env (and explicit empty
	// overrides) beat lower settings layers, launcher exports (in.env), and
	// inherited shell vars (excluding in.unset).
	env := make(map[string]string, len(in.shell)+len(in.env))
	setEnv := func(k, v string) {
		if _, set := env[k]; !set {
			env[k] = v
		}
	}
	model := ""
	for _, f := range files {
		s, err := readSettings(f)
		if err != nil {
			continue
		}
		if senv, ok := s["env"].(map[string]any); ok {
			for k, raw := range senv {
				if v, ok := raw.(string); ok {
					setEnv(k, v)
				}
			}
		}
		if m, ok := s["model"].(string); ok && model == "" {
			model = strings.TrimSpace(m)
		}
	}
	for k, v := range in.env {
		setEnv(k, v)
	}
	for k, v := range in.shell {
		if !slices.Contains(in.unset, k) {
			setEnv(k, v)
		}
	}
	for _, k := range ClaudeModelVars() {
		if env[k] != "" {
			return "", true
		}
	}
	if model == "" {
		return "default", true
	}
	if !proto.ValidModelID(model) {
		return "", false
	}
	return model, true
}
