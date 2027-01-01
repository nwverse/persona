package doctor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
)

// checkAgentSandbox is the doctor's line for the agent sandbox: whether it is on and where from, whether this machine
// can run it, and each kind of start's last status.
func checkAgentSandbox(dir string, lang i18n.Lang, onOf func(string) (bool, string), probe func() sandbox.Support, readStatus func(string) map[string]SandboxStatus) Check {
	c := Check{Name: "agent-sandbox", Status: DoctorOK, Items: []string{}}
	if onOf == nil {
		onOf = SandboxOn
	}
	if probe == nil {
		probe = sandboxProbe
	}
	if readStatus == nil {
		readStatus = ReadSandboxStatus
	}
	on, from := onOf(dir)
	support := probe() // macOS runs sandbox-exec true; Linux runs a real default-allow bwrap probe
	sup := sandbox.AgentSupport(support)
	supWhy := sup.WhyIn(lang)
	last := readStatus(dir)
	wheres := make([]string, 0, len(last))
	for w := range last {
		wheres = append(wheres, w)
	}
	slices.Sort(wheres)
	for _, w := range wheres {
		r := last[w]
		key := "node-doctor.sandbox_status_item"
		args := i18n.Args{"where": w, "status": sandboxWord(lang, r.State), "at": r.At.Local().Format("01-02 15:04")}
		if r.Why != "" {
			key = "node-doctor.sandbox_status_item_why"
			args["why"] = r.WhyIn(lang)
		}
		c.Items = append(c.Items, i18n.T(lang, key, args))
	}
	switch {
	case !on:
		if from == "" {
			c.Detail = i18n.T(lang, "node-doctor.sandbox_off_default")
		} else {
			c.Detail = i18n.T(lang, "node-doctor.sandbox_off_from", i18n.Args{"from": from})
		}
		switch sup.State {
		case sandbox.AgentActive:
			c.Detail = i18n.T(lang, "node-doctor.sandbox_off_available", i18n.Args{"detail": c.Detail})
			c.Hint = i18n.T(lang, "node-doctor.sandbox_enable_hint", i18n.Args{"path": filepath.Join(dir, sandbox.AgentOnFile)})
		case sandbox.AgentUnsupported:
			c.Detail = i18n.T(lang, "node-doctor.sandbox_off_unsupported", i18n.Args{"detail": c.Detail, "why": supWhy})
		default:
			c.Detail = i18n.T(lang, "node-doctor.sandbox_off_unavailable", i18n.Args{"detail": c.Detail, "why": supWhy})
		}
	case sup.State == sandbox.AgentUnsupported:
		c.Status = DoctorWarn
		c.Detail = i18n.T(lang, "node-doctor.sandbox_on_unsupported", i18n.Args{"why": supWhy})
		c.Hint = i18n.T(lang, "node-doctor.sandbox_runs_outside_hint")
	case sup.State == sandbox.AgentUnavailable:
		c.Status = DoctorWarn
		c.Detail = i18n.T(lang, "node-doctor.sandbox_on_unavailable", i18n.Args{"why": supWhy})
		c.Hint = i18n.T(lang, "node-doctor.sandbox_runs_outside_hint")
	default:
		c.Detail = i18n.T(lang, "node-doctor.sandbox_on", i18n.Args{"from": from, "limits": sandboxLimitsIn(support.OS, lang)})
		c.Hint = i18n.T(lang, "node-doctor.sandbox_environment_hint", i18n.Args{"env": SandboxEnv})
		for _, w := range wheres {
			if s := last[w].State; s == sandbox.AgentSkipped || s == sandbox.AgentUnavailable {
				c.Status = DoctorWarn
				c.Detail = i18n.T(lang, "node-doctor.sandbox_on_skipped", i18n.Args{"detail": c.Detail})
				c.Hint = i18n.T(lang, "node-doctor.sandbox_skipped_hint")
				break
			}
		}
	}
	if len(c.Items) > 0 {
		c.Detail = i18n.T(lang, "node-doctor.sandbox_with_recent", i18n.Args{
			"detail": c.Detail, "items": strings.Join(c.Items, i18n.T(lang, "node-doctor.item_separator")),
		})
	}
	return c
}

// SandboxEnv is the environment variable that overrides the sandbox switch.
const SandboxEnv = "PERSONA_AGENT_SANDBOX"

// SandboxOn resolves the switch for diagnosis and launch, with the process setting first.
func SandboxOn(dir string) (bool, string) {
	if v, ok := identity.LookupEnv(SandboxEnv); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "on", "true", "yes":
			return true, SandboxEnv + "=" + v
		case "0", "off", "false", "no":
			return false, SandboxEnv + "=" + v
		}
	}
	if _, err := os.Stat(filepath.Join(dir, sandbox.AgentOnFile)); err == nil {
		return true, filepath.Join(dir, sandbox.AgentOnFile)
	}
	return false, ""
}

func sandboxProbe() sandbox.Support { return sandbox.AgentProbe() }

func ReadSandboxStatus(dir string) map[string]SandboxStatus {
	all := map[string]SandboxStatus{}
	if b, err := os.ReadFile(filepath.Join(dir, SandboxStatusFile)); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	if all == nil {
		all = map[string]SandboxStatus{}
	}
	return all
}

// SandboxStatusFile keeps the last status of each kind of start.
const SandboxStatusFile = "agent-sandbox-status.json"

// sandboxLimitsIn renders the platform-specific sandbox limitations.
func sandboxLimitsIn(goos string, lang i18n.Lang) string {
	limits := i18n.T(lang, "node-doctor.sandbox_limits")
	switch goos {
	case "darwin":
		return i18n.T(lang, "node-doctor.sandbox_limits_darwin", i18n.Args{"limits": limits})
	case "linux":
		return i18n.T(lang, "node-doctor.sandbox_limits_linux", i18n.Args{"limits": limits})
	default:
		return limits
	}
}

// sandboxWord renders one sandbox status in the doctor's words. Unknown future states keep the old empty word.
func sandboxWord(lang i18n.Lang, state string) string {
	key := map[string]string{
		sandbox.AgentOff:         "node-doctor.sandbox_state_off",
		sandbox.AgentActive:      "node-doctor.sandbox_state_active",
		sandbox.AgentSkipped:     "node-doctor.sandbox_state_skipped",
		sandbox.AgentUnsupported: "node-doctor.sandbox_state_unsupported",
		sandbox.AgentUnavailable: "node-doctor.sandbox_state_unavailable",
	}[state]
	if key == "" {
		return ""
	}
	return i18n.T(lang, key)
}
