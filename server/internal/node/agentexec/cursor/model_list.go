package cursor

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// modelList parses `cursor-agent models` output ("<id> - <display name> [(current, default)]") and folds
// multi-level effort variants into one row per base model (keeping -fast tracks as their own folded row).
func modelList(out []byte) ([]proto.AgentModel, error) {
	type rawEntry struct {
		id        string
		name      string
		isCurrent bool
		isDefault bool
	}
	clean := textfmt.StripTerminalEscapes(string(out))
	var raw []rawEntry
	seen := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(clean))
	for sc.Scan() {
		line := strings.TrimSpace(strings.Map(func(r rune) rune {
			switch r {
			case '\u200b', '\u200c', '\u200d', '\ufeff':
				return -1
			default:
				return r
			}
		}, sc.Text()))
		if line == "" || strings.EqualFold(line, "Available models") || strings.HasPrefix(line, "Tip:") {
			continue
		}
		if strings.EqualFold(line, "No models available for this account.") {
			return nil, errors.New("Cursor CLI has no models available for this account")
		}
		body, isCurrent, isDefault := cutCursorModelTags(line)
		id, name, hasSep := strings.Cut(body, " - ")
		if hasSep {
			id, name = strings.TrimSpace(id), strings.TrimSpace(name)
		} else if strings.IndexFunc(body, unicode.IsSpace) >= 0 {
			continue
		} else {
			id, name = body, body
		}
		if !proto.ValidModelID(id) || seen[id] {
			continue
		}
		seen[id] = true
		raw = append(raw, rawEntry{id: id, name: cmp.Or(name, id), isCurrent: isCurrent, isDefault: isDefault})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("Cursor CLI model catalog returned no models")
	}

	explicitGroups := map[string]int{}
	for _, r := range raw {
		if gid, eff, _ := splitCursorModelVariant(r.id); eff != "" {
			explicitGroups[gid]++
		}
	}
	type groupItem struct {
		rawEntry
		effort string
	}
	type modelGroup struct {
		id    string
		fast  bool
		items []groupItem
	}
	groups := map[string]*modelGroup{}
	var order []string
	for _, r := range raw {
		gid, eff, fast := splitCursorModelVariant(r.id)
		if eff != "" && explicitGroups[gid] == 1 && !slices.ContainsFunc(raw, func(o rawEntry) bool { return o.id == gid }) {
			// A single level-like ID with no sibling variants stays a standalone model.
			gid, eff = r.id, ""
		} else if eff == "" && explicitGroups[r.id] > 0 {
			// A bare base ID alongside explicit level variants (e.g. gpt-5.3-codex) stands for medium.
			gid, eff = r.id, "medium"
		}
		g := groups[gid]
		if g == nil {
			g = &modelGroup{id: gid, fast: fast}
			groups[gid] = g
			order = append(order, gid)
		}
		g.items = append(g.items, groupItem{rawEntry: r, effort: eff})
	}

	uiEfforts := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	models := make([]proto.AgentModel, 0, len(order))
	currentIdx, defaultIdx := -1, -1
	for _, gid := range order {
		g := groups[gid]
		idx := len(models)
		hasCur := slices.ContainsFunc(g.items, func(it groupItem) bool { return it.isCurrent })
		hasDef := slices.ContainsFunc(g.items, func(it groupItem) bool { return it.isDefault })
		if hasCur && currentIdx < 0 {
			currentIdx = idx
		}
		if hasDef && defaultIdx < 0 {
			defaultIdx = idx
		}
		if len(g.items) == 1 && g.items[0].effort == "" {
			it := g.items[0]
			models = append(models, proto.AgentModel{ID: it.id, Name: it.name})
			continue
		}
		effortModels := make(map[string]string, len(g.items))
		var aliases []string
		activeEffort := ""
		for _, it := range g.items {
			if it.effort != "" && effortModels[it.effort] == "" {
				effortModels[it.effort] = it.id
			}
			if it.id != gid && !slices.Contains(aliases, it.id) {
				aliases = append(aliases, it.id)
			}
			if it.isCurrent && it.effort != "" && slices.Contains(uiEfforts, it.effort) {
				activeEffort = it.effort
			} else if activeEffort == "" && it.isDefault && it.effort != "" && slices.Contains(uiEfforts, it.effort) {
				activeEffort = it.effort
			}
		}
		var efforts []string
		var effortOptions []proto.ModelEffortOption
		for _, level := range uiEfforts {
			if concrete := effortModels[level]; concrete != "" {
				efforts = append(efforts, level)
				effortOptions = append(effortOptions, proto.ModelEffortOption{ID: proto.EffortID(level), Model: concrete})
			}
		}
		defEffort := activeEffort
		if defEffort == "" && len(efforts) > 0 {
			switch {
			case slices.Contains(efforts, "high"):
				defEffort = "high"
			case slices.Contains(efforts, "medium"):
				defEffort = "medium"
			default:
				defEffort = efforts[len(efforts)-1]
			}
		}
		models = append(models, proto.AgentModel{
			ID:            gid,
			Name:          stripCursorEffortName(g.items[0].name, g.fast),
			Efforts:       efforts,
			DefaultEffort: defEffort,
			EffortOptions: effortOptions,
			EffortModels:  effortModels,
			Aliases:       aliases,
		})
	}
	if currentIdx >= 0 {
		models[currentIdx].Default = true
	} else if defaultIdx >= 0 {
		models[defaultIdx].Default = true
	}
	return models, nil
}

func splitCursorModelVariant(id string) (groupID, effort string, fast bool) {
	stem := id
	if base, ok := strings.CutSuffix(stem, "-fast"); ok && base != "" {
		fast, stem = true, base
	}
	for _, suf := range []struct{ raw, norm string }{
		{"extra-high", "xhigh"},
		{"minimal", "minimal"},
		{"medium", "medium"},
		{"xhigh", "xhigh"},
		{"none", "none"},
		{"high", "high"},
		{"low", "low"},
		{"max", "max"},
	} {
		if base, ok := strings.CutSuffix(stem, "-"+suf.raw); ok && base != "" {
			if fast {
				return base + "-fast", suf.norm, true
			}
			return base, suf.norm, false
		}
	}
	return id, "", fast
}

func stripCursorEffortName(name string, fast bool) string {
	s := strings.TrimSpace(name)
	hadFast := false
	if fast && len(s) > 5 && strings.EqualFold(s[len(s)-5:], " fast") {
		hadFast = true
		s = strings.TrimSpace(s[:len(s)-5])
	}
	lower := strings.ToLower(s)
	for _, tail := range []string{" extra high", " xhigh", " minimal", " medium", " high", " low", " none", " max"} {
		if strings.HasSuffix(lower, tail) && len(s) > len(tail) {
			s = strings.TrimSpace(s[:len(s)-len(tail)])
			break
		}
	}
	if (fast || hadFast) && (len(s) < 5 || !strings.EqualFold(s[len(s)-5:], " fast")) {
		s += " Fast"
	}
	return cmp.Or(s, name)
}

func cutCursorModelTags(line string) (body string, isCurrent, isDefault bool) {
	open := strings.LastIndex(line, " (")
	if open <= 0 || !strings.HasSuffix(line, ")") || open+2 == len(line)-1 {
		return line, false, false
	}
	for part := range strings.SplitSeq(line[open+2:len(line)-1], ",") {
		switch strings.TrimSpace(part) {
		case "current":
			isCurrent = true
		case "default":
			isDefault = true
		default:
			return line, false, false
		}
	}
	return strings.TrimSpace(line[:open]), isCurrent, isDefault
}

// cursorACPModelContext summarizes the context-window and parameterized CLI options reported
// by Cursor ACP for one base model.
type cursorACPModelContext struct {
	DefaultWindow   int      // default/non-1m window in tokens (e.g. 300_000, 272_000)
	Has1M           bool     // true when ACP offers both a "1m" tier and a smaller tier
	ThoughtConfigID string   // ACP thought_level config option ID (e.g. "reasoning_effort", "reasoning", "effort")
	ThoughtDefault  string   // ACP default thought_level value (e.g. "high", "medium")
	ThoughtValues   []string // allowed thought_level option values (e.g. ["low", "medium", "high", "extra-high"])
	HasFastOption   bool     // true when ACP exposes a "fast" boolean config option
}

var (
	cursorACPContextCacheMu sync.RWMutex
	cursorACPContextCache   = map[string]cursorACPModelContext{}
)

func rememberCursorACPContexts(contexts map[string]cursorACPModelContext) {
	if len(contexts) == 0 {
		return
	}
	cursorACPContextCacheMu.Lock()
	defer cursorACPContextCacheMu.Unlock()
	if cursorACPContextCache == nil {
		cursorACPContextCache = map[string]cursorACPModelContext{}
	}
	for k, v := range contexts {
		key := strings.ToLower(strings.TrimSpace(k))
		if key == "" {
			continue
		}
		cp := v
		cp.ThoughtValues = slices.Clone(v.ThoughtValues)
		cursorACPContextCache[key] = cp
	}
}

func snapshotCursorACPContexts() map[string]cursorACPModelContext {
	cursorACPContextCacheMu.RLock()
	defer cursorACPContextCacheMu.RUnlock()
	if len(cursorACPContextCache) == 0 {
		return nil
	}
	out := make(map[string]cursorACPModelContext, len(cursorACPContextCache))
	maps.Copy(out, cursorACPContextCache)
	return out
}

// TerminalCLIModel translates a Persona Cursor model ID for non-ACP `cursor-agent --model <id>`
// terminal launches. Cursor's CLI rejects Persona's "[1m]" suffix directly, so when cached ACP
// catalog metadata describes the model's bracket parameters, this formats Cursor's native
// parameterized syntax (e.g. "gemini-4-neon[context=1m,reasoning_effort=high]",
// "gpt-6.2-sol[context=1m,reasoning=high,fast=true]", "aws-bedrock-ergo-1-0[context=1m]").
// When an explicit "[1m]" model is requested but ACP metadata is unavailable, does not support
// 1M, or does not accept the requested effort, TerminalCLIModel returns an actionable error
// rather than silently stripping "[1m]" and downgrading to the default context tier.
func TerminalCLIModel(model, effort string) (string, error) {
	return formatCursorTerminalCLIModel(model, effort, snapshotCursorACPContexts())
}

// PrepareTerminalCLIModel resolves model and optional explicit effort for a Cursor terminal pane
// launch. Explicit effort takes precedence over any effort suffix encoded in model. When an
// explicit "[1m]" model cannot be confirmed from cached ACP metadata, it invokes refresh once
// (if non-nil) and retries before returning an actionable error instead of silently downgrading.
func PrepareTerminalCLIModel(model, effort string, refresh func() error) (string, error) {
	cli, err := TerminalCLIModel(model, effort)
	if err != nil && refresh != nil {
		if refresh() == nil {
			cli, err = TerminalCLIModel(model, effort)
		}
	}
	return cli, err
}

// CachedTerminalCLIModel returns the CLI-formatted override for a Cursor launch when cached
// metadata translates (model, effort) to a distinct bracketed form, or "" otherwise.
func CachedTerminalCLIModel(kind, model, effort string) string {
	if kind != string(agentexec.FamilyCursor) {
		return ""
	}
	if cli, err := TerminalCLIModel(model, effort); err == nil && cli != model {
		return cli
	}
	return ""
}

// ResolveTerminalRestoreModel returns the CLI --model override for herdr resume_argv.
// For Cursor launches with an explicit "[1m]" model and no recorded cliModel, it confirms
// the parameterized CLI form from cached metadata (honoring explicit effort over any suffix
// and optionally refreshing via refresh on cold backfill) and returns ok=false when unconfirmable
// rather than silently stripping "[1m]".
func ResolveTerminalRestoreModel(program, model, effort, cliModel string, refresh func() error) (string, bool) {
	if cliModel != "" {
		return cliModel, true
	}
	if program != agentexec.CursorProgram || !strings.HasSuffix(strings.ToLower(strings.TrimSpace(model)), proto.OneMillionSuffix) {
		return "", true
	}
	cli, err := PrepareTerminalCLIModel(model, effort, refresh)
	if err != nil {
		return "", false
	}
	return cli, true
}

func formatCursorTerminalCLIModel(model, explicitEffort string, contexts map[string]cursorACPModelContext) (string, error) {
	raw := strings.TrimSpace(model)
	if raw == "" || !strings.HasSuffix(strings.ToLower(raw), proto.OneMillionSuffix) {
		return raw, nil
	}
	trimmed := strings.TrimSpace(proto.TrimModelWindow(raw))
	if trimmed == "" {
		return "", fmt.Errorf("invalid Cursor 1M model %q: choose a valid model from the Cursor catalog", raw)
	}
	if len(contexts) == 0 {
		return "", fmt.Errorf("cannot start Cursor terminal CLI with 1M context model %q: ACP model catalog metadata is unavailable to confirm its 1M CLI parameters; refresh the Cursor model catalog, use Cursor ACP runtime, or select the standard context model without [1m]", raw)
	}

	var base, suffixEffort string
	var fast bool
	mc, ok := contexts[strings.ToLower(trimmed)]
	if ok {
		base = trimmed
	} else {
		gid, eff, isFast := splitCursorModelVariant(trimmed)
		candBase := gid
		if isFast {
			candBase = strings.TrimSuffix(gid, "-fast")
		}
		if m, found := contexts[strings.ToLower(candBase)]; found {
			mc, ok = m, true
			base, suffixEffort, fast = candBase, eff, isFast
		}
	}
	if !ok {
		return "", fmt.Errorf("cannot start Cursor terminal CLI with 1M context model %q: no ACP catalog metadata found for %q; refresh the Cursor model catalog, use Cursor ACP runtime, or select the standard context model without [1m]", raw, trimmed)
	}
	if !mc.Has1M {
		return "", fmt.Errorf("cannot start Cursor terminal CLI with 1M context model %q: model %q does not support the 1M context tier in the current Cursor catalog; select a 1M-capable model or the standard context tier without [1m]", raw, base)
	}

	effort := cmp.Or(normalizeCursorACPEffort(explicitEffort), suffixEffort)
	params := []string{"context=1m"}
	if mc.ThoughtConfigID != "" {
		thoughtVal := resolveCursorTerminalThoughtValue(effort, mc.ThoughtDefault, mc.ThoughtValues)
		if thoughtVal == "" {
			return "", fmt.Errorf("cannot start Cursor terminal CLI with 1M context model %q: effort %q is not supported by %q (supported: %s); choose a supported effort or use Cursor ACP runtime", raw, effort, base, strings.Join(mc.ThoughtValues, ", "))
		}
		params = append(params, mc.ThoughtConfigID+"="+thoughtVal)
	} else if effort != "" {
		return "", fmt.Errorf("cannot start Cursor terminal CLI with 1M context model %q: model %q has no ACP reasoning/effort parameter to preserve effort %q; choose a model without that effort suffix or use Cursor ACP runtime", raw, base, effort)
	}
	if mc.HasFastOption {
		if fast {
			params = append(params, "fast=true")
		} else {
			params = append(params, "fast=false")
		}
	} else if fast {
		return "", fmt.Errorf("cannot start Cursor terminal CLI with 1M context model %q: model %q has no ACP fast parameter to preserve fast mode; choose a non-fast model or use Cursor ACP runtime", raw, base)
	}
	return base + "[" + strings.Join(params, ",") + "]", nil
}

func resolveCursorTerminalThoughtValue(effort, def string, allowed []string) string {
	want := strings.ToLower(strings.TrimSpace(effort))
	if want == "" {
		want = strings.ToLower(strings.TrimSpace(def))
	}
	if want == "" {
		return ""
	}
	if len(allowed) == 0 {
		return want
	}
	match := func(target string) (string, bool) {
		for _, v := range allowed {
			if strings.EqualFold(strings.TrimSpace(v), target) {
				return strings.TrimSpace(v), true
			}
		}
		return "", false
	}
	if v, ok := match(want); ok {
		return v
	}
	switch want {
	case "xhigh":
		if v, ok := match("extra-high"); ok {
			return v
		}
		if v, ok := match("extra_high"); ok {
			return v
		}
	case "extra-high", "extra_high":
		if v, ok := match("xhigh"); ok {
			return v
		}
	}
	return ""
}

func parseACPModelContext(opt acpConfigOption) (cursorACPModelContext, bool) {
	var has1M bool
	var non1MWindow int
	curWindow := parseCursorContextOption(opt.CurrentValue)
	for _, v := range opt.Options {
		if strings.EqualFold(strings.TrimSpace(v.Value), "1m") {
			has1M = true
			continue
		}
		if w := parseCursorContextOption(v.Value); w > 0 && non1MWindow == 0 {
			non1MWindow = w
		}
	}
	if has1M && non1MWindow > 0 {
		defWin := non1MWindow
		if curWindow > 0 && curWindow != 1_000_000 {
			defWin = curWindow
		}
		return cursorACPModelContext{DefaultWindow: defWin, Has1M: true}, true
	}
	if curWindow > 0 {
		return cursorACPModelContext{DefaultWindow: curWindow, Has1M: false}, true
	}
	if non1MWindow > 0 {
		return cursorACPModelContext{DefaultWindow: non1MWindow, Has1M: false}, true
	}
	if has1M {
		return cursorACPModelContext{DefaultWindow: 1_000_000, Has1M: false}, true
	}
	return cursorACPModelContext{}, false
}

// applyCursorACPContexts annotates base models with their ACP default context window and
// synthesizes a sibling "<id>[1m]" entry for every model whose ACP configOptions advertise
// both a smaller context tier (e.g. 300k / 272k) and a 1M tier.
func applyCursorACPContexts(models []proto.AgentModel, contexts map[string]cursorACPModelContext) []proto.AgentModel {
	if len(models) == 0 || len(contexts) == 0 {
		return models
	}
	existing := make(map[string]bool, len(models))
	for _, m := range models {
		existing[strings.ToLower(strings.TrimSpace(m.ID))] = true
	}
	out := make([]proto.AgentModel, 0, len(models)+len(contexts))
	for _, m := range models {
		lowID := strings.ToLower(strings.TrimSpace(m.ID))
		mc, ok := contexts[lowID]
		if !ok {
			if base, cut := strings.CutSuffix(lowID, "-fast"); cut && base != "" {
				mc, ok = contexts[base]
			}
		}
		if ok && mc.DefaultWindow > 0 && m.ContextWindow == 0 {
			m.ContextWindow = mc.DefaultWindow
		}
		out = append(out, m)
		if !ok || !mc.Has1M || strings.HasSuffix(lowID, proto.OneMillionSuffix) {
			continue
		}
		variantID := m.ID + proto.OneMillionSuffix
		if existing[strings.ToLower(variantID)] {
			continue
		}
		existing[strings.ToLower(variantID)] = true
		out = append(out, synthesizeCursor1MVariant(m))
	}
	return out
}

func synthesizeCursor1MVariant(base proto.AgentModel) proto.AgentModel {
	v := proto.AgentModel{
		ID:            base.ID + proto.OneMillionSuffix,
		Name:          cursorOneMillionVariantName(base.Name),
		ContextWindow: 1_000_000,
		Default:       false,
		Efforts:       slices.Clone(base.Efforts),
		DefaultEffort: base.DefaultEffort,
	}
	if len(base.EffortOptions) > 0 {
		v.EffortOptions = make([]proto.ModelEffortOption, len(base.EffortOptions))
		for i, opt := range base.EffortOptions {
			v.EffortOptions[i] = proto.ModelEffortOption{
				ID:    opt.ID,
				Model: appendOneMillionSuffix(opt.Model),
			}
		}
	}
	if len(base.EffortModels) > 0 {
		v.EffortModels = make(map[string]string, len(base.EffortModels))
		for k, concrete := range base.EffortModels {
			v.EffortModels[k] = appendOneMillionSuffix(concrete)
		}
	}
	if len(base.Aliases) > 0 {
		v.Aliases = make([]string, 0, len(base.Aliases))
		for _, a := range base.Aliases {
			v.Aliases = append(v.Aliases, appendOneMillionSuffix(a))
		}
	}
	return v
}

func cursorOneMillionVariantName(baseName string) string {
	name := strings.TrimSpace(baseName)
	if name == "" {
		return "1M"
	}
	low := strings.ToLower(name)
	if strings.Contains(low, "(1m") {
		return name
	}
	if strings.HasSuffix(low, " 1m") || strings.Contains(low, " 1m ") {
		return name + " (1M context)"
	}
	return name + " (1M)"
}

func appendOneMillionSuffix(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || strings.HasSuffix(strings.ToLower(id), proto.OneMillionSuffix) {
		return id
	}
	return id + proto.OneMillionSuffix
}
