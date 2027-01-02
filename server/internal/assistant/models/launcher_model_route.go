package models

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A model_route failure ("Unknown model ID: X", #35897) is evidence against the one model that could not be routed,
// not against the channel: the same launcher still starts a different model it lists. The record keeps that model
// (RouteModel) so the gates that know which model a start asks for can let another one through; a gate that does
// not know (a start on the launcher's default, which is what a check runs) still finds the launcher unusable.

// failedRouteModel is the model a model_route failure names: the one the result says it ran, else the one the raw
// error's last "Unknown model ID:" line names (routeModelID). "" when neither says for certain: the failure then holds
// against the whole launcher. The raw error, not the one-line summary the record keeps, is read: the summary joins the
// error with the next line of detail, which would read as part of the id (#35918 review).
func failedRouteModel(model, rawErr string) string {
	if m := strings.TrimSpace(model); m != "" {
		return m
	}
	lines := strings.Split(textfmt.StripTerminalEscapes(rawErr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		lower := strings.ToLower(lines[i])
		for _, marker := range []string{"unknown model id:", "no account match for model "} {
			if j := strings.Index(lower, marker); j >= 0 {
				return routeModelID(lines[i][j+len(marker):])
			}
		}
	}
	return ""
}

// routeModelID is the model id that opens rest, the words after "Unknown model ID:" on their line: a quoted id, else
// the words up to the first sentence break (". ", "; ", ", ", " - "). An id is one token, or a display label whose
// every later word starts with a capital, a digit or "(" ("Gemini 4 Neon (Medium)"); anything else ("gemini-x see
// logs", an unclosed quote) is no id for certain, and "" makes the failure the launcher's.
func routeModelID(rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return ""
	}
	if q := rest[0]; q == '"' || q == '\'' || q == '`' {
		end := strings.IndexByte(rest[1:], q)
		if end < 0 {
			return ""
		}
		return plausibleRouteModel(strings.TrimSpace(rest[1:1+end]), true)
	}
	for _, brk := range []string{". ", "; ", ", ", " - ", "\t"} {
		if i := strings.Index(rest, brk); i >= 0 {
			rest = rest[:i]
		}
	}
	return plausibleRouteModel(strings.TrimRight(strings.TrimSpace(rest), ".,;:"), false)
}

// plausibleRouteModel is id when it reads as a model id or label (routeModelID), else "". Quotes say where a quoted
// id ends, so its words need no capitals.
func plausibleRouteModel(id string, quoted bool) string {
	if id == "" || utf8.RuneCountInString(id) > 80 {
		return ""
	}
	for _, r := range id {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" -_.:/()[]@+", r) {
			return ""
		}
	}
	words := strings.Fields(id)
	for i := 1; i < len(words) && !quoted; i++ {
		if r, _ := utf8.DecodeRuneInString(words[i]); !unicode.IsUpper(r) && !unicode.IsDigit(r) && r != '(' {
			return ""
		}
	}
	return strings.Join(words, " ")
}

// nextRouteModel is what a record keeps after a result of kind on it. ErrKindModelRoute
// is isolated to its (machine, channel, model) fault domain: the record keeps the
// failing model, and never widens to a whole-channel block.
func nextRouteModel(old LauncherHealth, kind string, r HealthResult, rawErr string) (model string, wide bool) {
	if r.Ok || kind != ErrKindModelRoute {
		return "", false
	}
	return failedRouteModel(r.Model, rawErr), false
}

// ModelRouteScoped reports whether r is a failing model_route record. Such a
// record belongs to its (machine, channel, model) fault domain and never marks
// the whole channel unusable.
func (r LauncherHealth) ModelRouteScoped() bool {
	return r.Kind == ErrKindModelRoute && r.Failing()
}

// RouteModelOnly reports whether r is a failing model_route record. Kept for the
// execution-declaration consumers that gate a start on its model.
func (r LauncherHealth) RouteModelOnly() bool {
	return r.ModelRouteScoped()
}

func (c *Component) defaultModelForRoute(ctx context.Context, machine, launcher string) string {
	if m := strings.TrimSpace(c.cachedLauncherDefaultModel(ctx, machine, launcher)); m != "" {
		return m
	}
	for _, name := range []string{launcher} {
		if l, ok := c.ManagedOn(ctx, machine, name); ok {
			if m := strings.TrimSpace(l.Model); m != "" {
				return m
			}
		}
	}
	return ""
}

func (c *Component) routeModelMatches(ctx context.Context, r LauncherHealth, machine, launcher, model string) bool {
	if proto.SameLauncherModel(model, r.RouteModel) {
		return true
	}
	return modelsMatch(model, r.RouteModel, c.LauncherModelAliases(ctx, machine, launcher, model),
		c.LauncherModelAliases(ctx, machine, launcher, r.RouteModel))
}

// routeSpares reports whether r's model_route failure leaves model on launcher usable.
// A model_route failure is strictly scoped to the model it names: explicit sibling
// models are always spared, and a default start is spared when the launcher's known
// default model differs from the failed one.
func (c *Component) routeSpares(ctx context.Context, r LauncherHealth, machine, launcher, model string) bool {
	if !r.ModelRouteScoped() {
		return false
	}
	model = strings.TrimSpace(model)
	if r.RouteModel == "" {
		// An unattributed model_route failure never blocks an explicit sibling model.
		return model != ""
	}
	if model == "" {
		def := c.defaultModelForRoute(ctx, machine, launcher)
		if def == "" {
			return false
		}
		return !c.routeModelMatches(ctx, r, machine, launcher, def)
	}
	return !c.routeModelMatches(ctx, r, machine, launcher, model)
}

// LauncherUnusableFor is LauncherUnusable for a start that asks for model ("" for the launcher's default): a
// model_route failure on another model leaves it usable; any other failure is the launcher's (#35897).
func (c *Component) LauncherUnusableFor(ctx context.Context, machine, launcher, model string) (LauncherHealth, bool) {
	r, bad := c.LauncherUnusable(ctx, machine, launcher)
	if bad {
		if r.Kind == ErrKindModelRoute && c.routeSpares(ctx, r, machine, launcher, model) {
			return r, false
		}
		return r, true
	}
	r, ok := c.launcherHealthWithSessionLimits(ctx, machine, launcher)
	if ok && r.ModelRouteScoped() && !c.routeSpares(ctx, r, machine, launcher, model) {
		return r, true
	}
	return r, false
}

// recheckLauncherModelNow runs or joins one on-demand probe for a model-scoped
// route failure, asking for the failing model explicitly.
func (c *Component) recheckLauncherModelNow(ctx context.Context, machine, launcher, model string) (HealthResult, bool, bool) {
	key := HealthKey(machine, launcher)
	rc, run, observed := c.claimHealthRecheckKey(ctx, machine, launcher, key, HealthRecheckThrottle, nil)
	if rc == nil {
		return HealthResult{}, false, false
	}
	if run {
		c.runHealthRecheckKey(ctx, machine, launcher, key, rc, false, observed, model)
	}
	select {
	case <-rc.done:
		return rc.res, rc.got, true
	case <-ctx.Done():
		return HealthResult{}, false, false
	}
}

// LauncherUnusableNowFor is LauncherUnusableNow for a start that asks for model: a model_route failure on another
// model neither refuses it nor spends a probe on the launcher's default.
func (c *Component) LauncherUnusableNowFor(ctx context.Context, machine, launcher, model string) (LauncherHealth, bool) {
	r, bad := c.LauncherUnusableFor(ctx, machine, launcher, model)
	if !bad {
		return r, false
	}
	if r.Kind == ErrKindModelRoute {
		if mode, _ := c.onDemandProbeMode(ctx, machine, launcher, r); mode != healthProbeActive {
			return r, bad
		}
		probeModel := strings.TrimSpace(model)
		if probeModel == "" {
			probeModel = strings.TrimSpace(r.RouteModel)
		}
		c.recheckLauncherModelNow(ctx, machine, launcher, probeModel)
		return c.LauncherUnusableFor(ctx, machine, launcher, model)
	}
	if r.Kind == ErrKindNotInTerminal || r.Kind == ErrKindTerminalReview {
		return r, bad
	}
	if mode, _ := c.onDemandProbeMode(ctx, machine, launcher, r); mode == healthProbeNone {
		return r, bad
	}
	c.RecheckLauncherNow(ctx, machine, launcher)
	return c.LauncherUnusableFor(ctx, machine, launcher, model)
}

// dropSparedRouteFlags leaves out of a launch's unhealthy flags those whose every failing record is a model_route
// failure on a model other than model ("": nothing is left out).
func (c *Component) dropSparedRouteFlags(ctx context.Context, d ExecDecl, flags []assistantwire.LaunchMachineFlagInput, model string) []assistantwire.LaunchMachineFlagInput {
	if strings.TrimSpace(model) == "" || len(flags) == 0 {
		return flags
	}
	spared := func(f assistantwire.LaunchMachineFlagInput) bool {
		routes, found := d.unhealthyPairRoutes[f.Machine], false
		for i, pair := range d.unhealthyPairs[f.Machine] {
			if pair != [2]string{f.Runtime, f.Channel} {
				continue
			}
			if i >= len(routes) || !c.routeSpares(ctx, routes[i], f.Machine, routes[i].Launcher, model) {
				return false
			}
			found = true
		}
		return found
	}
	return slices.DeleteFunc(slices.Clone(flags), spared)
}
