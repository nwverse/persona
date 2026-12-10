package tonecards

import (
	"slices"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/tonecard/tonecardadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// What the owner's card shows at most: changes listed, and runes of a reason, a card's rules and a reference.
const (
	summaryChangesMost = 12
	summaryReasonMost  = 200
	summaryRulesMost   = 240
	summaryRefMost     = 60
)

// Summary is the owner's confirmation card text in l: who asks and why, the one conversation it is about, a rollback,
// then the cards added, changed and removed and the bindings changed, in plain words.
func (a Ask) Summary(l i18n.Lang) string {
	var lines []string
	if a.by != "" {
		lines = append(lines, i18n.T(l, "assistant-tone.summary_by_extension", i18n.Args{"extension": clip(a.by, summaryRefMost)}))
	} else {
		lines = append(lines, i18n.T(l, "assistant-tone.summary_by_owner"))
	}
	if r := oneLine(a.reason); r != "" {
		lines = append(lines, i18n.T(l, "assistant-tone.reason", i18n.Args{"reason": clip(r, summaryReasonMost)}))
	}
	if a.conversation != "" {
		lines = append(lines, i18n.T(l, "assistant-tone.conversation", i18n.Args{"conversation": clip(string(a.conversation), summaryRefMost)}))
	}
	if a.rollback != 0 {
		lines = append(lines, i18n.T(l, "assistant-tone.rollback", i18n.Args{"revision": int64(a.rollback)}))
	}
	changes := append(a.cardChanges(l), a.bindingChanges(l)...)
	if len(changes) > summaryChangesMost {
		more := len(changes) - summaryChangesMost + 1
		changes = append(changes[:summaryChangesMost-1], i18n.T(l, "assistant-tone.more", i18n.Args{"count": more}))
	}
	return strings.Join(append(lines, changes...), "\n")
}

// cardChanges are the cards the change adds, changes and removes, each added or changed one with what it says.
func (a Ask) cardChanges(l i18n.Lang) []string {
	var out []string
	for _, card := range a.next.Cards {
		k := cardIndex(a.base.Cards, card.ID)
		name := clip(oneLine(card.Name), summaryRefMost)
		switch {
		case k < 0:
			out = append(out, i18n.T(l, "assistant-tone.card_added", i18n.Args{"name": name, "version": int64(card.Version)}))
		case a.base.Cards[k].Version != card.Version:
			out = append(out, i18n.T(l, "assistant-tone.card_changed", i18n.Args{"name": name,
				"from": int64(a.base.Cards[k].Version), "to": int64(card.Version)}))
		default:
			continue
		}
		out = append(out, "  "+i18n.T(l, "assistant-tone.card_rules", i18n.Args{"rules": clip(oneLine(card.Rules), summaryRulesMost)}))
	}
	for _, card := range a.base.Cards {
		if cardIndex(a.next.Cards, card.ID) < 0 {
			out = append(out, i18n.T(l, "assistant-tone.card_retired", i18n.Args{"name": clip(oneLine(card.Name), summaryRefMost)}))
		}
	}
	return out
}

// bindingChanges are the bindings the change adds, points at another card and removes, by the place each names.
func (a Ask) bindingChanges(l i18n.Lang) []string {
	var out []string
	for _, b := range a.next.Bindings {
		k := slices.IndexFunc(a.base.Bindings, func(o assistantwire.ToneBinding) bool { return samePlace(o, b) })
		if k >= 0 && a.base.Bindings[k].Card == b.Card {
			continue
		}
		if b.Card == "" {
			out = append(out, i18n.T(l, "assistant-tone.binding_none", i18n.Args{"place": placeWords(l, b)}))
		} else {
			out = append(out, i18n.T(l, "assistant-tone.binding_use", i18n.Args{"name": a.cardName(b.Card), "place": placeWords(l, b)}))
		}
	}
	for _, b := range a.base.Bindings {
		if slices.ContainsFunc(a.next.Bindings, func(o assistantwire.ToneBinding) bool { return samePlace(o, b) }) {
			continue
		}
		if b.Card == "" {
			out = append(out, i18n.T(l, "assistant-tone.binding_stop_none", i18n.Args{"place": placeWords(l, b)}))
		} else {
			out = append(out, i18n.T(l, "assistant-tone.binding_stop", i18n.Args{"name": a.cardName(b.Card), "place": placeWords(l, b)}))
		}
	}
	return out
}

// cardName is the card's name as the change leaves it, or as it was for a card the change removes.
func (a Ask) cardName(id assistantwire.ToneCardID) string {
	for _, cards := range [][]assistantwire.ToneCard{a.next.Cards, a.base.Cards} {
		if k := cardIndex(cards, id); k >= 0 {
			return clip(oneLine(cards[k].Name), summaryRefMost)
		}
	}
	return string(id)
}

// samePlace says whether two bindings name the same place, whatever card each puts there.
func samePlace(a, b assistantwire.ToneBinding) bool {
	a.Card, b.Card = "", ""
	return a == b
}

// placeWords is the place a binding names in plain words, its parts joined by a middle dot.
func placeWords(l i18n.Lang, b assistantwire.ToneBinding) string {
	var parts []string
	switch b.Surface {
	case assistantwire.ToneSurfaceMainChat:
		parts = append(parts, i18n.T(l, "assistant-tone.surface_main_chat"))
	case assistantwire.ToneSurfaceBriefing:
		parts = append(parts, i18n.T(l, "assistant-tone.surface_briefing"))
	case assistantwire.ToneSurfaceVoice:
		parts = append(parts, i18n.T(l, "assistant-tone.surface_voice"))
	case assistantwire.ToneSurfacePush:
		parts = append(parts, i18n.T(l, "assistant-tone.surface_push"))
	case assistantwire.ToneSurfaceInboxDraft:
		parts = append(parts, i18n.T(l, "assistant-tone.surface_inbox_draft"))
	case assistantwire.ToneSurfaceToneAdapt:
		parts = append(parts, i18n.T(l, "assistant-tone.surface_tone_adapt"))
	case assistantwire.ToneSurfaceChannelReply:
		parts = append(parts, i18n.T(l, "assistant-tone.surface_channel_reply"))
	}
	switch b.Audience {
	case assistantwire.ToneAudienceOwner:
		parts = append(parts, i18n.T(l, "assistant-tone.audience_owner"))
	case assistantwire.ToneAudienceContact:
		parts = append(parts, i18n.T(l, "assistant-tone.audience_contact"))
	case assistantwire.ToneAudienceGroup:
		parts = append(parts, i18n.T(l, "assistant-tone.audience_group"))
	case assistantwire.ToneAudienceAgent:
		parts = append(parts, i18n.T(l, "assistant-tone.audience_agent"))
	}
	switch b.Setting {
	case assistantwire.ToneSettingFamiliar:
		parts = append(parts, i18n.T(l, "assistant-tone.setting_familiar"))
	case assistantwire.ToneSettingLargeGroup:
		parts = append(parts, i18n.T(l, "assistant-tone.setting_large_group"))
	case assistantwire.ToneSettingPublicProfessional:
		parts = append(parts, i18n.T(l, "assistant-tone.setting_public_professional"))
	}
	if b.Channel != "" {
		parts = append(parts, i18n.T(l, "assistant-tone.place_channel", i18n.Args{"channel": clip(string(b.Channel), summaryRefMost)}))
	}
	if b.Conversation != "" {
		parts = append(parts, i18n.T(l, "assistant-tone.place_conversation", i18n.Args{"conversation": clip(string(b.Conversation), summaryRefMost)}))
	}
	if b.Contact != "" {
		parts = append(parts, i18n.T(l, "assistant-tone.place_contact", i18n.Args{"contact": clip(string(b.Contact), summaryRefMost)}))
	}
	return strings.Join(parts, " · ")
}

// Outward says whether the change can reach what is written as the owner (Inbox drafts, rewrites, channel replies):
// a binding added, changed or removed at a place where the owner speaks, or a card added, changed or removed that is
// bound at one. The owner's card for such a change is an outward decision.
func (a Ask) Outward() bool {
	changedCard := func(id assistantwire.ToneCardID) bool {
		k, j := cardIndex(a.base.Cards, id), cardIndex(a.next.Cards, id)
		return k < 0 || j < 0 || a.base.Cards[k].Version != a.next.Cards[j].Version
	}
	for _, set := range [][]assistantwire.ToneBinding{a.next.Bindings, a.base.Bindings} {
		for _, b := range set {
			if !asOwnerPlace(b) {
				continue
			}
			if (b.Card != "" && changedCard(b.Card)) || !slices.Contains(a.base.Bindings, b) || !slices.Contains(a.next.Bindings, b) {
				return true
			}
		}
	}
	return false
}

// asOwnerPlace says whether a binding can match a place where the owner speaks: its surface is one, or it names no
// surface and an audience other than the owner and Agents.
func asOwnerPlace(b assistantwire.ToneBinding) bool {
	if b.Surface != "" {
		return tonecardadapt.Speaker(b.Surface) == assistantwire.ToneSpeakerAsOwner
	}
	return b.Audience != assistantwire.ToneAudienceOwner && b.Audience != assistantwire.ToneAudienceAgent
}

// oneLine is s with its white space, line breaks included, collapsed to single spaces and control characters dropped.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// clip is s cut to at most n runes, an ellipsis marking the cut.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
