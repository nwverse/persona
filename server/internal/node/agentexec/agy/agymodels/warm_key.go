package agymodels

import (
	"context"
	"crypto/sha256"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/proto"
)

// runtimeGOOS is the sign-in GOOS seam; production is the running platform.
var runtimeGOOS = runtime.GOOS

// agyWarmKeyFor is the key a request's worker has and how to start one, and the request with a managed launcher's
// default model filled in. ok is false for a request that must run cold.
func (r *Runs) agyWarmKeyForFacts(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, facts Facts) (key modelpool.WarmKey, launch modelpool.Launch, req proto.ModelRunParams, ok bool, err error) {
	req = p
	if err := ctx.Err(); err != nil {
		return key, launch, req, false, err
	}
	home, defaultDataRoot := facts.home, facts.dataRoot
	var proc modelpool.ProcKey
	provider := ""
	realDataRoot, sourceHome := defaultDataRoot, home
	profileStamp := ""
	var profileIDValue, profileBin string
	var managedEnv []string
	if id, isProfile := profileID(p.Launcher); isProfile {
		env, err := profile.EnabledEnv(home, id)
		if err != nil {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, err
		}
		bin := facts.builtinBin
		if bin == "" {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		profileStamp, _, err = profile.ReadSignIn(home, id)
		if err != nil {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, err
		}
		proc = modelpool.NewProcKey(profile.Scope(id), sha256.Sum256([]byte(bin)))
		profileIDValue, profileBin = id, bin
		realDataRoot, sourceHome = env["ANTIGRAVITY_CLI_CONFIG_DIR"], ""
	} else if facts.channel.registered {
		l, env, prov, ready := facts.channel.launcher, facts.channel.env, facts.channel.provider, facts.channel.ready
		if !ready {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		// A launcher's extra arguments go before agy's subcommand in `personad launch`; with them its process is not
		// the plain `agy acp` a worker runs, so it stays cold.
		if len(l.Args) > 0 {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		provider = prov
		env, _ = sourceproxy.ApplyLazyEnv(facts.warmProxy, env, sourceproxy.BackgroundSource(p.Purpose))
		proc = modelpool.NewProcKey("managed:"+l.Name, modelpool.ChannelFingerprint(provider, env, l.Headers))
		managedEnv = slices.Clone(env)
		if managedEnv == nil {
			managedEnv = []string{}
		}
		// The launcher's model is its default, as `personad launch` gives it when the request names none; the model is
		// set per session, never part of the process.
		if req.Model == "" {
			req.Model = l.Model
		}
	} else if builtinAgyBacked {
		bin := facts.builtinBin
		if bin == "" {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		proc = modelpool.NewProcKey("builtin:"+bin, [32]byte{})
	} else {
		proc = modelpool.NewProcKey("shell:"+facts.launcherCommand, [32]byte{})
	}

	if managedEnv != nil {
		realDataRoot, sourceHome = modelpool.AgyDataRootForEnv(managedEnv, home, defaultDataRoot)
	}
	settingsJSON, err := modelpool.AgyModelRunSettingsFrom(realDataRoot, provider, nil, nil)
	if err != nil {
		return modelpool.WarmKey{}, modelpool.Launch{}, p, false, err
	}
	launch = modelpool.NewLaunch(settingsJSON, managedEnv, sourceHome, profileIDValue, profileBin)
	signInStamp := profileStamp
	if profileIDValue == "" && provider == "" {
		// agy's own sign-in: another account replaces the worker; agy's hourly refresh of the same account's token or
		// moving the same account between token file and keychain does not (#20670).
		confirmed := true
		signInStamp = agy.EffectiveSignInStampWith(filepath.Join(realDataRoot, agy.LegacyTokenFile), managedEnv, runtimeGOOS, func() string {
			stamp := r.keychain(ctx)
			confirmed = stamp != "" || runtimeGOOS != "darwin"
			return stamp
		})
		if !confirmed || ctx.Err() != nil {
			return key, launch, req, false, ctx.Err()
		}
	}
	key = modelpool.NewWarmKey(proc, provider, sha256.Sum256(settingsJSON), signInStamp, realDataRoot)
	return key, launch, req, true, nil
}
