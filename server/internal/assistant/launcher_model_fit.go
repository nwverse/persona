package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- a caller's model on the launcher a new Agent starts with ----
//
// A tier's or preset's model was checked against its launcher's list when it was chosen (chooseTierCandidate); a
// model the caller named itself (task_plan, agent_start) was only checked for its spelling (checkModelID), so a model
// family such as "gemini" reached the launcher as a model ID and the start failed there ("Unknown model ID: gemini").
// fitStartModel holds that model to the launcher's own list before anything starts: a bare family name becomes the
// launcher's model of that family (its default, else the first it lists), and a model of a family the launcher lists
// none of is refused with the models it does list. A list that can't be read or names models of no family the hub can
// tell (aliases, a gateway's own names), or a model of a family the list has (perhaps newer than the list), goes on
// as before: nothing is refused or replaced on a guess.

// modelFamilies are the family names a caller may give in place of a model ID (proto.ModelFamily).
var modelFamilies = []string{"claude", "gemini", "gpt"}

// fitModelListMax bounds the models a refusal names.
const fitModelListMax = 8

// fitStartModel holds own's model (the caller's) in params to params' launcher on m, as fitLauncher left it. Only a
// bare family name reads the launcher's list (a node call at most every few minutes); any other model is checked
// against the list only when it is already at hand, so an ordinary start asks its computer nothing more.
func (s *Service) fitStartModel(ctx context.Context, m Device, own startPick, params map[string]any) error {
	model, _ := params["model"].(string)
	launcher, _ := params["launcher"].(string)
	if own.model == "" || model != own.model || launcher == "" {
		return nil
	}
	alias := strings.ToLower(strings.TrimSpace(model))
	family := alias
	var declared []string
	if slices.Contains(modelFamilies, alias) {
		if _, ok := s.resolveLauncherModel(ctx, m.ID, launcher, model); ok {
			return nil // listed under that very name, or a list that can't be read
		}
		declared = s.declaredLauncherModels(ctx, m.ID, launcher)
		if id := s.launcherFamilyModel(ctx, m.ID, launcher, family, declared); id != "" {
			params["model"] = id
			if params["explicit_model"] == model {
				params["explicit_model"] = id
			}
			return nil
		}
	} else {
		if family = proto.ModelFamily(proto.ChannelModel{}, model); family == "" {
			return nil // a model of no family the hub can tell: the launcher decides
		}
		var known bool
		if declared, known = s.cachedLauncherModels(ctx, m.ID, launcher); !known {
			return nil
		}
		if _, ok := s.resolveLauncherModel(ctx, m.ID, launcher, model); ok {
			return nil
		}
	}
	// Refused only when the list says what it runs: every model it lists is of a family, and none is model's.
	if len(declared) == 0 || slices.ContainsFunc(declared, func(d string) bool {
		f := proto.ModelFamily(proto.ChannelModel{}, d)
		return f == "" || f == family
	}) {
		return nil
	}
	return i18n.Err("assistant-tasks.model_not_on_launcher", i18n.Args{
		"launcher": launcher, "model": model, "machine": firstNonEmpty(m.Name, m.ID), "models": fitModelList(declared),
	})
}

// cachedLauncherModels is the launcher's declared list on machine when it was read a few minutes ago at most (as
// declaredLauncherModels), without asking the node; false when it is not at hand.
func (s *Service) cachedLauncherModels(ctx context.Context, machine, launcher string) ([]string, bool) {
	key := launcherModelCacheKey(ctx, machine, launcher)
	c := &s.models
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.cacheAt == nil || time.Since(c.cacheAt[key]) >= 5*time.Minute || len(c.declared[key]) == 0 {
		return nil, false
	}
	return c.declared[key], true
}

// launcherFamilyModel is the model of family the launcher on machine runs for it: its default when that is of the
// family, else the first of the family it lists; "" when it lists none.
func (s *Service) launcherFamilyModel(ctx context.Context, machine, launcher, family string, declared []string) string {
	of := func(id string) bool { return proto.ModelFamily(proto.ChannelModel{}, id) == family }
	if _, def := s.launcherModelResolution(ctx, machine, launcher); def != "" && of(def) {
		return def
	}
	if i := slices.IndexFunc(declared, of); i >= 0 {
		return declared[i]
	}
	return ""
}

// fitModelList is declared for a refusal: each model once, at most fitModelListMax, "—" for none.
func fitModelList(declared []string) string {
	var out []string
	for _, d := range declared {
		if d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return "—"
	}
	if len(out) > fitModelListMax {
		out = append(out[:fitModelListMax], "…")
	}
	return strings.Join(out, ", ")
}
