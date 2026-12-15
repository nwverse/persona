package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// PickEfforts returns a copy so a chat parser cannot change the pick validator.
func PickEfforts() []string { return slices.Clone(pickEfforts) }

func (c *Component) chatDefault(ctx context.Context, d ExecDecl, machine string, dp *assistantwire.TrackDispatchDefaults) (string, proto.ExecutionSpec) {
	var l string
	var s proto.ExecutionSpec
	if dp != nil {
		l = dp.Launcher
		s = proto.ExecutionSpec{Runtime: dp.Runtime, Channel: dp.Channel, Model: dp.Model, Effort: dp.Effort}
	}
	if l == "" && s.Runtime == "" && s.Channel == "" {
		b, err := c.ResolveModel(ctx, "assistant")
		if err == nil {
			l, _ = strings.CutPrefix(b.Provider, "launcher.")
			s.Model, s.Effort = cmp.Or(s.Model, b.Model), cmp.Or(s.Effort, b.Effort)
		}
		if l == "" {
			l = c.host.AssistantDefaultLauncher(ctx)
		}
	}
	if a, ok := d.Alias(l); ok {
		s = s.Inherit(a.Spec)
	}
	if l == "" && (s.Runtime != "" || s.Channel != "") {
		v := d.Resolve(s, machine)
		if !v.Blocked() {
			return v.Launcher, v.Spec
		}
	}
	return l, s
}

// SessionExecutionView reads the public row first. The active segment can run on another computer.
func (c *Component) SessionExecutionView(ctx context.Context, q assistantwire.ChatModelQuery, dp *assistantwire.TrackDispatchDefaults, send ChatSendModel) (assistantwire.ChatModelCatalog, error) {
	ctx = WithLauncherPurpose(ctx, "assistant")
	t := q.Target
	machine, sid := t.MachineID, t.SessionID
	lang := i18n.Lang(q.Lang)
	out := assistantwire.ChatModelCatalog{Efforts: PickEfforts(), Default: true}
	unavailable := i18n.Err("assistant-feishu_cards.model_unavailable")
	if machine == "" || t.Agent() {
		return out, unavailable
	}
	if sid != "" {
		row, ok := c.host.Session(ctx, machine, sid)
		if !ok || !row.Assistant || row.Archived || row.IsDeleted() || row.PaneID != "" {
			return out, unavailable
		}
		out.Running = row.Status == proto.StatusWorking || row.State == proto.StateWorking
		out.Switching = row.PendingSwitch != nil
		p, fixed, err := c.ReadModelPick(ctx, machine, sid)
		if err != nil {
			return out, err
		}
		out.Default = !fixed
		l, m, e, err := c.BotMainModel(ctx, machine, sid, lang, send)
		if err != nil {
			return out, err
		}
		out.Launcher = l
		out.Current = proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: cmp.Or(p.Model, m), Effort: cmp.Or(p.Effort, e)}
		machine = c.host.LogicalExecutionMachine(ctx, machine, sid)
	}
	d := c.ExecDeclFor(ctx, "assistant")
	if sid == "" {
		out.Launcher, out.Current = c.chatDefault(ctx, d, machine, dp)
	}
	if a, ok := d.Alias(out.Launcher); ok {
		out.Current = out.Current.Inherit(a.Spec)
	}
	if out.Launcher != "" {
		listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := c.AskLauncherModels(listCtx, machine, out.Launcher, false)
		if err != nil {
			return out, err
		}
		out.Listed = c.WithCustomModels(ctx, machine, out.Launcher, res)
		out.CandidateListed = q.Candidate != "" && ListsModel(out.Listed, q.Candidate)
	}
	out.Choices = d.Verdicts(machine, lang)
	for i := range out.Choices {
		v := &out.Choices[i]
		if v.Level != proto.CombinationBlocked && !c.chatReady(ctx, machine, d.launcherFor(v.Spec.Runtime, v.Spec.Channel), v.Spec.Model) {
			v.Level = proto.CombinationBlocked
			v.Alternatives = d.alternatives(v.Spec, machine)
		}
		if v.Level == proto.CombinationBlocked {
			v.Alternatives = c.chatAlternatives(ctx, d, machine, v.Alternatives)
		}
	}
	out.Aliases = d.chatAliases(machine, out.Choices)
	return out, nil
}

func (c *Component) chatReady(ctx context.Context, machine, l, m string) bool {
	if l == "" {
		return false
	}
	if _, bad := c.LauncherUnusable(ctx, machine, l); bad {
		return false
	}
	if _, bad := c.ModelQuotaUnavailable(ctx, machine, l, m); bad {
		return false
	}
	_, cooling := c.ModelCapacityCooldown(ctx, machine, l, "", m, time.Now())
	return !cooling
}

func (c *Component) chatAlternatives(ctx context.Context, d ExecDecl, machine string, specs []proto.ExecutionSpec) []proto.ExecutionSpec {
	var out []proto.ExecutionSpec
	for _, s := range specs {
		if v := d.Judge(s, machine); !v.Blocked() && c.chatReady(ctx, machine, v.Launcher, v.Spec.Model) {
			out = append(out, v.Spec)
			if len(out) == maxAlternatives {
				break
			}
		}
	}
	return out
}

// Prefer an explicit catalog default. Keep tied candidates so a caller can ask instead of guessing.
func (d ExecDecl) chatAliases(machine string, choices []proto.CombinationVerdict) []assistantwire.ChatModelAlias {
	var out []assistantwire.ChatModelAlias
	defaults := map[string]bool{}
	add := func(name string, s proto.ExecutionSpec, preferred bool) {
		if name == "" || defaults[name] && !preferred {
			return
		}
		if preferred && !defaults[name] {
			out = slices.DeleteFunc(out, func(a assistantwire.ChatModelAlias) bool { return a.Name == name })
			defaults[name] = true
		}
		s.Effort = ""
		a := assistantwire.ChatModelAlias{Name: name, Spec: s}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	for _, v := range choices {
		s := v.Spec
		if v.Level == proto.CombinationBlocked || s.Model == "" {
			continue
		}
		l := d.launcherFor(s.Runtime, s.Channel)
		a, _ := d.Alias(l)
		var row proto.ChannelModel
		for _, m := range d.channelOn(s.Channel, machine).Models {
			if m.Canonical == s.Model {
				row = m
				break
			}
		}
		family := proto.ModelFamily(row, s.Model)
		switch family {
		case "gpt", "gemini", "claude":
			add(family, s, a.Spec.Model == s.Model)
		}
		if s.Runtime != "claude" {
			continue
		}
		for _, tier := range claudeTierAliases {
			target, conflict := d.modelAlias(machine, l, tier)
			if conflict {
				continue
			}
			if target == s.Model || target == "" && slices.Contains(strings.FieldsFunc(strings.ToLower(s.Model), func(r rune) bool { return r == '-' || r == '/' || r == '.' }), tier) {
				add(tier, s, target != "" || a.Spec.Model == s.Model)
			}
		}
	}
	return out
}

func (d ExecDecl) chatResolve(machine string, base, patch proto.ExecutionSpec) ExecVerdict {
	s := patch.Inherit(base)
	if patch.Runtime != "" && patch.Runtime != base.Runtime {
		s.Channel, s.Model = patch.Channel, patch.Model
	} else if patch.Channel != "" && patch.Channel != base.Channel && patch.Runtime == "" {
		s.Runtime = d.Channels[patch.Channel].Runtime
		if s.Runtime != base.Runtime {
			s.Model = patch.Model
		}
	}
	if patch.Effort == "" && s.Runtime != base.Runtime {
		s.Effort = SanitizeSwitchEffort(s.Runtime, s.Effort)
	}
	v := d.Resolve(s, machine)
	if v.Blocked() && patch.Model != "" && patch.Channel == "" && patch.Runtime == "" {
		// Only an incompatible model may change the inherited route. A busy or unhealthy route stays explicit.
		for _, r := range v.Reasons {
			if r.Code == proto.ReasonModelNotOffered {
				return d.Resolve(patch, machine)
			}
		}
	}
	return v
}

// ChatStart fills the route before Start so even an effort-only choice becomes a durable start pick.
func (c *Component) ChatStart(ctx context.Context, machine string, p assistantwire.StartParams, patch proto.ExecutionSpec, dp *assistantwire.TrackDispatchDefaults) (assistantwire.StartParams, error) {
	ctx = WithLauncherPurpose(ctx, "assistant")
	d := c.ExecDeclFor(ctx, "assistant")
	l, base := c.chatDefault(ctx, d, machine, dp)
	patch = patch.Trimmed()
	if patch.IsZero() || machine == "" || (proto.IsExternalLauncher(l) || base.Runtime == "" || base.Channel == "") && patch.Model == "" && patch.Runtime == "" && patch.Channel == "" {
		return p, i18n.Err("assistant-feishu_cards.model_refused")
	}
	v := d.chatResolve(machine, base, patch)
	if v.Blocked() {
		return p, v.Err()
	}
	if v.Spec.Runtime == "" || v.Spec.Channel == "" || !c.chatReady(ctx, machine, v.Launcher, v.Spec.Model) {
		return p, i18n.Err("assistant-feishu_cards.model_refused")
	}
	p.MachineID, p.Runtime, p.Channel, p.Model, p.Effort, p.RequireLauncher = machine, v.Spec.Runtime, v.Spec.Channel, v.Spec.Model, v.Spec.Effort, true
	return p, nil
}

// ChatTargetExecution completes a partial change against the saved pick or the current segment.
func (c *Component) ChatTargetExecution(ctx context.Context, q assistantwire.ChatModelSwitchReq, before ConversationExecution) (ConversationExecution, []proto.ExecutionSpec, error) {
	ctx = WithLauncherPurpose(ctx, "assistant")
	d := c.ExecDeclFor(ctx, "assistant")
	patch := proto.ExecutionSpec(q.Patch).Trimmed()
	if patch.IsZero() {
		return before, nil, i18n.Err("assistant-feishu_cards.model_refused")
	}
	p, ok, err := c.ReadModelPick(ctx, q.Target.MachineID, q.Target.SessionID)
	if err != nil {
		return before, nil, err
	}
	if ok {
		before.Launcher, before.Runtime, before.Channel, before.Model, before.Effort = p.Launcher, p.Runtime, p.Channel, p.Model, p.Effort
	}
	base := proto.ExecutionSpec{Runtime: before.Runtime, Channel: before.Channel, Model: before.Model, Effort: before.Effort}
	if a, ok := d.Alias(before.Launcher); ok {
		base = base.Inherit(a.Spec)
	}
	if q.ListedLauncher != "" {
		if q.ListedLauncher != before.Launcher || patch.Model == "" || patch.Runtime != "" || patch.Channel != "" || patch.Effort != "" {
			return before, nil, i18n.Err("assistant-feishu_cards.model_refused")
		}
		if proto.IsExternalLauncher(before.Launcher) {
			before.Model = patch.Model
			return before, nil, nil
		}
	}
	v := d.chatResolve(before.Machine, base, patch)
	if v.Blocked() || q.ListedLauncher != "" && v.Launcher != q.ListedLauncher || !c.chatReady(ctx, before.Machine, v.Launcher, v.Spec.Model) {
		return before, c.chatAlternatives(ctx, d, before.Machine, d.alternatives(v.Spec, before.Machine)), i18n.Err("assistant-feishu_cards.model_refused")
	}
	before.Launcher, before.Runtime, before.Channel, before.Model, before.Effort = v.Launcher, v.Spec.Runtime, v.Spec.Channel, v.Spec.Model, v.Spec.Effort
	return before, nil, nil
}
