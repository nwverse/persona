package models

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A launcher that is the computer's own CLI (proto.ManagedLauncher.Local, docs/integrations/launchers.md "This
// computer's CLI"): the program signs in and reaches its gateway by itself. Only what the owner registered decides
// that, never the launcher's name.

func (in LauncherInput) local() bool { return in.Local != nil && *in.Local }

// checkLocal is Check for a local launcher: a name, Claude Code, and nothing that names a gateway or a credential.
// The model is optional (none passes no --model).
func (in LauncherInput) checkLocal() error {
	if in.Kind != "" && in.Kind != "launcher" || in.Agent != "" && in.Agent != "claude" || in.API != "" && in.API != "messages" {
		return i18n.Err("assistant-models_launchers.err_local_claude")
	}
	text := func(v *string) bool { return v != nil && strings.TrimSpace(*v) != "" }
	given := func(m map[string]*string) bool {
		for _, v := range m {
			if keyGiven(v) {
				return true
			}
		}
		return false
	}
	// Auth "api_key" is the default an app sends with every edit; it names nothing.
	if strings.TrimSpace(in.BaseURL) != "" || keyGiven(in.APIKey) || keyGiven(in.APIKeyReference) || in.Auth != "" && in.Auth != "api_key" ||
		given(in.MachineKeys) || given(in.MachineKeyReferences) || text(in.Headers) || text(in.Proxy) || text(in.NoProxy) ||
		text(in.RemoteBaseURL) || given(in.MachineBaseURLs) || text(in.ViaMachine) || in.Preset != "" {
		return i18n.Err("assistant-models_launchers.err_local_gateway")
	}
	if in.OwnService != nil && *in.OwnService != proto.OwnServiceUse {
		return i18n.Err("assistant-models_launchers.err_local_own_service")
	}
	if !managedLauncherName.MatchString(in.Name) || slices.Contains(ReservedLauncherNames, in.Name) {
		return i18n.Err("assistant-models_launchers.err_name")
	}
	if in.DisplayName != nil {
		if d := strings.TrimSpace(*in.DisplayName); utf8.RuneCountInString(d) > maxDisplayName || strings.IndexFunc(d, unicode.IsControl) >= 0 {
			return i18n.Err("assistant-models_launchers.err_display_name")
		}
	}
	if in.Program != nil && !validProgram(strings.TrimSpace(*in.Program)) {
		return i18n.Err("assistant-models_launchers.err_program")
	}
	if err := in.CheckProvider(); err != nil {
		return err
	}
	for _, a := range in.Args {
		if !strings.HasPrefix(a, "-") {
			return i18n.Err("assistant-models_launchers.err_arg_dash", i18n.Args{"arg": strconv.Quote(a)})
		}
	}
	return nil
}

// localNameTaken says whether name is another's, for a new local launcher: it may stand in for a shell's or a PATH
// launcher of the same name (on the computers in its scope), and for nothing else. It reads the computers' raw lists:
// the views already leave out runtimes' launchers.
func localNameTaken(zshrc []ZshrcLaunchers, stored []StoredLauncher, name string) bool {
	return slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name }) ||
		slices.ContainsFunc(zshrc, func(m ZshrcLaunchers) bool {
			return slices.ContainsFunc(m.Launchers, func(l proto.Launcher) bool {
				source := cmp.Or(compat.Source(l.Source), "zshrc")
				// "persona" is a managed one the computer still lists: stored, above, says which there are.
				return l.Name == name && !MachineSource(source) && source != "persona"
			})
		})
}

// validProgram: one program, not a command line: a name on PATH, an absolute path (a Windows one too: the computer
// that runs it may be one) or a "~/" path. "" is claude.
func validProgram(p string) bool {
	if strings.ContainsAny(p, "\n\r\x00") {
		return false
	}
	drive := len(p) > 2 && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
	return p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~/") || drive || !strings.ContainsAny(p, `/\`)
}
