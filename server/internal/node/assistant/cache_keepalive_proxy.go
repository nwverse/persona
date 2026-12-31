package assistant

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProbeView is the portable projection of the launcher Probe read by proxy resolution.
type ProbeView struct {
	env   map[string]string
	shell map[string]string
	unset []string
}

// NewProbeView builds a launcher probe projection.
func NewProbeView(env, shell map[string]string, unset []string) ProbeView {
	return ProbeView{env: env, shell: shell, unset: unset}
}

func (p ProbeView) Env() map[string]string   { return p.env }
func (p ProbeView) Shell() map[string]string { return p.shell }
func (p ProbeView) Unset() []string          { return p.unset }
func (p ProbeView) IsZero() bool             { return p.env == nil && p.shell == nil && len(p.unset) == 0 }

// Compaction is the portable projection of compaction policy fields read by proxy resolution.
type Compaction struct {
	profile       string
	endpoint      string
	endpointKnown bool
	ownSettings   string
	probe         *ProbeView
}

// NewCompaction builds the compaction projection.
func NewCompaction(profile, endpoint string, endpointKnown bool, ownSettings string, probe *ProbeView) Compaction {
	return Compaction{
		profile:       profile,
		endpoint:      endpoint,
		endpointKnown: endpointKnown,
		ownSettings:   ownSettings,
		probe:         probe,
	}
}

func (c Compaction) Profile() string     { return c.profile }
func (c Compaction) Endpoint() string    { return c.endpoint }
func (c Compaction) EndpointKnown() bool { return c.endpointKnown }
func (c Compaction) OwnSettings() string { return c.ownSettings }
func (c Compaction) Probe() *ProbeView   { return c.probe }

// ProxyEnvInput carries pure node-side facts for ClaudeEffectiveProxyEnv so the port stays narrow.
type ProxyEnvInput struct {
	home             string
	defaultClaudeDir string
	adminLayers      []string
	managed          proto.ManagedLauncher
	isManaged        bool
	managedEnv       []string
	managedSettings  map[string]string
}

// NewProxyEnvInput builds the Data-In values for ClaudeEffectiveProxyEnv.
func NewProxyEnvInput(home, defaultClaudeDir string, adminLayers []string, managed proto.ManagedLauncher, isManaged bool, managedEnv []string, managedSettings map[string]string) ProxyEnvInput {
	return ProxyEnvInput{
		home:             home,
		defaultClaudeDir: defaultClaudeDir,
		adminLayers:      adminLayers,
		managed:          managed,
		isManaged:        isManaged,
		managedEnv:       managedEnv,
		managedSettings:  managedSettings,
	}
}

// ProxyEnvDeps lists only the 2 node-side IO/probe lookups ClaudeEffectiveProxyEnv needs.
type ProxyEnvDeps interface {
	KeptProbe(ctx context.Context, launcher string) (ProbeView, error)
	ReadSettingsEnvMap(arg, cwd, home string) map[string]string
}

func userNoProxyFromSettings(d ProxyEnvDeps, profileDir, home string) map[string]string {
	user := d.ReadSettingsEnvMap(filepath.Join(profileDir, "settings.json"), "", home)
	out := map[string]string{}
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		if v := user[k]; v != "" {
			out[k] = v
		}
	}
	return out
}

func managedSettingsProxyLayer(in ProxyEnvInput, d ProxyEnvDeps, l proto.ManagedLauncher, profileDir, endpoint string) map[string]string {
	env := maps.Clone(in.managedSettings)
	if env == nil {
		env = map[string]string{}
	}
	if ours := env["NO_PROXY"]; modelswitch.MergesNoProxy(l) && ours != "" {
		user := userNoProxyFromSettings(d, profileDir, in.home)
		for _, k := range []string{"NO_PROXY", "no_proxy"} {
			if theirs := user[k]; theirs != "" {
				env[k] = modelswitch.MergeNoProxy(ours, theirs)
			} else {
				delete(env, k)
			}
		}
	}
	dir := profileDir
	if custom := env["CLAUDE_CONFIG_DIR"]; custom != "" {
		dir = proto.ExpandHome(custom, in.home)
	}
	user := d.ReadSettingsEnvMap(filepath.Join(dir, "settings.json"), "", in.home)
	var dead []string
	for _, k := range netdiag.ProxyVars {
		if _, ours := env[k]; ours {
			continue
		}
		if v := user[k]; v != "" && !netdiag.ProxyAnswers(v) {
			dead = append(dead, k)
		}
	}
	if len(dead) > 0 && netdiag.GatewayAnswers(cmp.Or(endpoint, l.BaseURL)) {
		for _, k := range dead {
			env[k] = ""
		}
	}
	return env
}

// ClaudeEffectiveProxyEnv resolves the effective proxy environment (both spellings of HTTP_PROXY, HTTPS_PROXY,
// ALL_PROXY and NO_PROXY) for a Claude assistant start, mirroring Claude Code's precedence (administrator policy >
// Persona settings > launcher/project/user settings > effective process environment) and managed-launcher dead-proxy
// stripping.
func ClaudeEffectiveProxyEnv(in ProxyEnvInput, d ProxyEnvDeps, launcher, cwd, settings, configPath string, c Compaction) map[string]string {
	keys := ProxyEnvKeys()
	profileDir := cmp.Or(configPath, c.Profile())
	if in.isManaged {
		l := in.managed
		if profileDir == "" {
			if dir := modelswitch.ProviderEnv(l, "", "", false)["CLAUDE_CONFIG_DIR"]; dir != "" {
				profileDir = proto.ExpandHome(dir, in.home)
			} else {
				profileDir = in.defaultClaudeDir
			}
		}
		shell := EnvListToMap(os.Environ())
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		probe, err := d.KeptProbe(ctx, "")
		cancel()
		if err == nil {
			shell = probe.Shell()
		}
		own := in.managedEnv
		clear := modelswitch.EnvClearFor(l)
		if modelswitch.MergesNoProxy(l) {
			userNP := userNoProxyFromSettings(d, profileDir, in.home)
			own = modelswitch.WithInheritedNoProxy(own, func(k string) string { return cmp.Or(userNP[k], shell[k]) })
		}
		procList := append(modelswitch.WithoutEnv(modelswitch.EnvList(ResolveProxyEnvFromLayers(nil, shell, keys)), clear), own...)
		procList = netdiag.WithoutDeadProxies(procList, own, c.Endpoint(), nil)
		base := EnvListToMap(procList)

		var layers []map[string]string
		for _, f := range in.adminLayers {
			layers = append(layers, d.ReadSettingsEnvMap(f, cwd, in.home))
		}
		if settings != "" {
			layers = append(layers, d.ReadSettingsEnvMap(settings, cwd, in.home))
		} else {
			layers = append(layers, managedSettingsProxyLayer(in, d, l, profileDir, c.Endpoint()))
		}
		layers = append(layers, d.ReadSettingsEnvMap(c.OwnSettings(), cwd, in.home))
		if cwd != "" {
			layers = append(layers,
				d.ReadSettingsEnvMap(filepath.Join(cwd, ".claude", "settings.local.json"), cwd, in.home),
				d.ReadSettingsEnvMap(filepath.Join(cwd, ".claude", "settings.json"), cwd, in.home),
			)
		}
		if profileDir != "" {
			layers = append(layers, d.ReadSettingsEnvMap(filepath.Join(profileDir, "settings.json"), cwd, in.home))
		}
		return ResolveProxyEnvFromLayers(layers, base, keys)
	}

	if profileDir == "" {
		profileDir = filepath.Join(in.home, ".claude")
	}
	var probe ProbeView
	if p := c.Probe(); p != nil {
		probe = *p
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		p, err := d.KeptProbe(ctx, launcher)
		cancel()
		if err == nil {
			probe = p
		}
	}
	readEnv := func(arg, dir, home string) (map[string]string, error) {
		return d.ReadSettingsEnvMap(arg, dir, home), nil
	}
	layers, shell := ClaudeEnvLayers(NewProbeEnv(nil, probe.Env(), probe.Shell(), probe.Unset()), c.OwnSettings(), profileDir, cwd, in.home, readEnv, func() []string { return in.adminLayers })
	if cwd == "" {
		layers = nil
		for _, f := range in.adminLayers {
			layers = append(layers, d.ReadSettingsEnvMap(f, "", in.home))
		}
		layers = append(layers,
			d.ReadSettingsEnvMap(c.OwnSettings(), "", in.home),
			d.ReadSettingsEnvMap(filepath.Join(profileDir, "settings.json"), "", in.home),
			probe.Env(),
		)
	}
	if settings != "" {
		adminCount := len(in.adminLayers)
		ours := d.ReadSettingsEnvMap(settings, cwd, in.home)
		layers = append(append(append([]map[string]string{}, layers[:adminCount]...), ours), layers[adminCount:]...)
	}
	return ResolveProxyEnvFromLayers(layers, shell, keys)
}
