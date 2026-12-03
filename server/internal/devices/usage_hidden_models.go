package devices

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
)

// usage.hidden_models: single model groups the usage bars leave out (docs/server/usage-windows.md "Configuration").
//
// An Antigravity account reports its quota in two groups ("Gemini Models", "Claude and GPT models"); an owner who uses
// only one of them can hide the other without hiding the provider (usage.hidden_providers). Each entry is
// "<provider>:<model>", such as "antigravity:Claude and GPT models": the provider is canonicalized as hidden_providers'
// are (agy and antigravity are one), the model is compared trimmed and case-insensitively with a window's Model.
//
// Display only, like hidden_providers: the three usage window routes drop the matching windows from their answer, after
// the Antigravity local and external rows were paired (reconcileAntigravityUsage), so the pairing still sees every
// window; the poll and the scheduler's capacity view keep them.

const (
	hiddenModelsMost    = 16
	hiddenModelNameMost = 64 // characters
)

// hiddenUsageModel is one parsed entry of usage.hidden_models.
type hiddenUsageModel struct {
	provider string // canonical (canonicalUsageProvider)
	model    string // trimmed, as written
}

// parseHiddenUsageModel reads "<provider>:<model>"; false when the provider is not a provider name or the model is empty,
// too long or has a control character. The model may itself hold a colon: only the first one splits.
func parseHiddenUsageModel(entry string) (hiddenUsageModel, bool) {
	provider, model, ok := strings.Cut(entry, ":")
	if !ok {
		return hiddenUsageModel{}, false
	}
	h := hiddenUsageModel{provider: canonicalUsageProvider(provider), model: strings.TrimSpace(model)}
	if !providerName.MatchString(h.provider) || h.model == "" || len([]rune(h.model)) > hiddenModelNameMost ||
		strings.ContainsFunc(h.model, unicode.IsControl) {
		return hiddenUsageModel{}, false
	}
	return h, true
}

func (h hiddenUsageModel) String() string { return h.provider + ":" + h.model }

// key is what two entries are compared by: the same entry in another case is the same entry.
func (h hiddenUsageModel) key() string { return strings.ToLower(h.String()) }

// hides says whether the window w of account a (whose canonical provider is provider) is this entry's model group. An
// Antigravity window also matches by its quota scope (antigravityQuotaScope): an external source's group windows carry
// no Model, and the group's other spellings ("Claude/GPT") are the same group.
func (h hiddenUsageModel) hides(provider string, a proto.UsageAccount, w proto.UsageWindow) bool {
	if provider != h.provider {
		return false
	}
	if m := strings.TrimSpace(w.Model); m != "" && strings.EqualFold(m, h.model) {
		return true
	}
	if provider == antigravityUsageProvider {
		scope := antigravityQuotaScope(a, w)
		return scope != "" && scope == antigravityModelScope(h.model)
	}
	return false
}

// sortedHiddenUsageModels deduplicates (case-insensitively, the first spelling kept) and sorts the entries.
func sortedHiddenUsageModels(in []hiddenUsageModel) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range in {
		if k := h.key(); !seen[k] {
			seen[k] = true
			out = append(out, h.String())
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a), strings.ToLower(b)), cmp.Compare(a, b))
	})
	return out
}

// canonicalHiddenUsageModels is manager.json's usage.hidden_models as the manager uses it: entries that do not parse are
// left out and at most hiddenModelsMost are kept, so a hand edit's mistake hides nothing rather than stopping the
// usage section from loading.
func canonicalHiddenUsageModels(in []string) []string {
	var parsed []hiddenUsageModel
	for _, entry := range in {
		if h, ok := parseHiddenUsageModel(entry); ok && len(parsed) < hiddenModelsMost {
			parsed = append(parsed, h)
		}
	}
	return sortedHiddenUsageModels(parsed)
}

// cleanHiddenModels is the admin route's check: the canonical list, or false when an entry does not parse or there are
// too many.
func cleanHiddenModels(in []string) ([]string, bool) {
	if len(in) > hiddenModelsMost {
		return nil, false
	}
	parsed := make([]hiddenUsageModel, 0, len(in))
	for _, entry := range in {
		h, ok := parseHiddenUsageModel(entry)
		if !ok {
			return nil, false
		}
		parsed = append(parsed, h)
	}
	return sortedHiddenUsageModels(parsed), true
}

// hideUsageModels drops the windows of the hidden model groups from the answer's accounts, and an account whose every
// window it dropped. An account with no window to begin with (a balance, a gateway that can't be read) stays. The
// input and its windows are not changed: the merged list is shared with the poll.
func hideUsageModels(in []proto.UsageAccount, hidden []string) []proto.UsageAccount {
	var models []hiddenUsageModel
	for _, entry := range hidden {
		if h, ok := parseHiddenUsageModel(entry); ok {
			models = append(models, h)
		}
	}
	if len(models) == 0 || len(in) == 0 {
		return in
	}
	out := make([]proto.UsageAccount, 0, len(in))
	for _, a := range in {
		provider := canonicalUsageProvider(a.Provider)
		isHidden := func(w proto.UsageWindow) bool {
			return slices.ContainsFunc(models, func(h hiddenUsageModel) bool { return h.hides(provider, a, w) })
		}
		if !slices.ContainsFunc(a.Windows, isHidden) {
			out = append(out, a)
			continue
		}
		kept := slices.DeleteFunc(slices.Clone(a.Windows), isHidden)
		if len(kept) == 0 {
			continue
		}
		a.Windows = kept
		out = append(out, a)
	}
	return out
}
