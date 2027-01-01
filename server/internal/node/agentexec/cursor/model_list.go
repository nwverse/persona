package cursor

import (
	"bufio"
	"cmp"
	"errors"
	"slices"
	"strings"
	"unicode"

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

// cursorACPModelContext summarizes the context-window options reported by Cursor ACP for one base model.
type cursorACPModelContext struct {
	DefaultWindow int  // default/non-1m window in tokens (e.g. 300_000, 272_000)
	Has1M         bool // true when ACP offers both a "1m" tier and a smaller tier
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
