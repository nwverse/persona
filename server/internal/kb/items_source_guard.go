package kb

import (
	"strings"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The Lark document channels share canonical records with the user-sync channel. These constants keep the
// isolation policy independent of any one extension's display name.
const (
	larkLiveKBEntry = "docs_live_kb"

	itemConflictSource  = "source_conflict"
	itemConflictAccount = "account_conflict"

	reasonCrossSource     = "cross_source_denied"
	reasonAccountMismatch = "account_mismatch"
	reasonSelfClaimShell  = "self_origin_cannot_claim_unscoped_shell"
)

// larkLikeSource reports whether a trusted source or a source-ref channel belongs to the Lark family. The check is
// deliberately narrow to names already used by the gateway, user sync and Lark document connectors; unrelated
// connectors keep the general canonical merge behavior.
func larkLikeSource(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	return name == larkLiveKBEntry || strings.Contains(name, "lark")
}

// fallbackSourceChannel derives a channel for legacy items that carry no explicit SourceRef. External Lark document
// connectors use their own connector id as the trusted source, while their refs use the shared "lark" channel.
func fallbackSourceChannel(source string) string {
	source = strings.TrimSpace(source)
	if source == larksyncwire.ConnectorID || strings.Contains(strings.ToLower(source), "larksync") {
		return larksyncwire.ConnectorID
	}
	if larkLikeSource(source) {
		return gatewaySource
	}
	return source
}

func validSourceAccount(account string) bool {
	account = strings.TrimSpace(account)
	if account == "" || len(account) > 256 {
		return false
	}
	for _, r := range account {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// normalizedSourceRefs fills omitted channels from the trusted fallback. It deliberately does not inherit another
// ref's explicit channel: a legacy record with one empty and one explicit channel must remain visibly mixed.
func normalizedSourceRefs(refs []kbwire.SourceRef, fallback string) []kbwire.SourceRef {
	out := make([]kbwire.SourceRef, len(refs))
	copy(out, refs)
	for i := range out {
		if strings.TrimSpace(out[i].Channel) == "" {
			out[i].Channel = fallback
		}
		out[i].Channel = strings.TrimSpace(out[i].Channel)
		out[i].Account = strings.TrimSpace(out[i].Account)
		out[i].Entry = strings.TrimSpace(out[i].Entry)
	}
	return out
}

func sourceChannelSet(refs []kbwire.SourceRef, fallback string) map[string]bool {
	channels := map[string]bool{}
	for _, ref := range refs {
		if ref.Channel != "" {
			channels[ref.Channel] = true
		}
	}
	if len(refs) == 0 && fallback != "" {
		channels[fallback] = true
	}
	return channels
}

func sourceAccountSet(refs []kbwire.SourceRef) (map[string]bool, bool) {
	accounts := map[string]bool{}
	for _, ref := range refs {
		raw := strings.TrimSpace(ref.Account)
		if raw == "" {
			continue
		}
		if !validSourceAccount(raw) {
			return accounts, false
		}
		accounts[raw] = true
	}
	return accounts, true
}

func isLiveKBRef(ref kbwire.SourceRef) bool {
	entry := strings.ToLower(strings.TrimSpace(ref.Entry))
	channel := strings.ToLower(strings.TrimSpace(ref.Channel))
	return entry == larkLiveKBEntry || channel == larkLiveKBEntry
}

func hasLiveKBRef(refs []kbwire.SourceRef) bool {
	for _, ref := range refs {
		if isLiveKBRef(ref) {
			return true
		}
	}
	return false
}

func independentUpstreamRefs(refs []kbwire.SourceRef) []kbwire.SourceRef {
	out := make([]kbwire.SourceRef, 0, len(refs))
	for _, ref := range refs {
		if !isLiveKBRef(ref) {
			out = append(out, ref)
		}
	}
	return out
}

func onlyAccount(accounts map[string]bool) (string, bool) {
	if len(accounts) != 1 {
		return "", false
	}
	for account := range accounts {
		return account, true
	}
	return "", false
}

func mergeItemSources(have, add []kbwire.SourceRef) []kbwire.SourceRef {
	return larksyncwire.MergeSources(have, add)
}

func itemWriteConflict(it *Item, code, reason string) *kbwire.ItemConflict {
	key := it.CanonicalKey
	if key == "" {
		key = it.ID
	}
	return &kbwire.ItemConflict{Key: key, Code: code, Reason: reason, Permanent: true}
}

func rejectItemWrite(res *kbwire.ItemsWriteAck, index int, conflict *kbwire.ItemConflict) {
	conflict.Index = index
	res.Conflicts = append(res.Conflicts, *conflict)
	res.Rejected = append(res.Rejected, *conflict)
	// A refused entry is still one batch item that was not written, keeping the legacy count semantics intact.
	res.Skipped++
}

// canonicalTargetByNames resolves a canonical record through the store's alias/name cache. It covers requests
// without a canonical key whose own ID or aliases name an existing canonical item.
func (e *Engine) canonicalTargetByNames(it *Item) (*Item, bool) {
	if e == nil || e.Store == nil || it == nil {
		return nil, false
	}
	for _, name := range itemLookupNames(it) {
		if named, ok := e.Store.canonicalItemByName(it.Kind, name); ok && canonicalPairCompatible(named, it) {
			return named, true
		}
	}
	return nil, false
}

// admittedIncomingSources validates the connector-bound source identity. Empty channels inherit the trusted
// connector source; an explicit channel naming another connector is never accepted from that call.
func admittedIncomingSources(incoming *Item, source string) ([]kbwire.SourceRef, map[string]bool, bool, *kbwire.ItemConflict) {
	fallback := fallbackSourceChannel(source)
	if fallback == "" {
		return nil, nil, false, itemWriteConflict(incoming, itemConflictSource, reasonCrossSource)
	}
	refs := normalizedSourceRefs(incoming.Sources, fallback)
	for _, ref := range refs {
		if ref.Channel != fallback {
			return nil, nil, false, itemWriteConflict(incoming, itemConflictSource, reasonCrossSource)
		}
	}
	accounts, valid := sourceAccountSet(refs)
	if !valid || len(accounts) > 1 {
		return nil, nil, false, itemWriteConflict(incoming, itemConflictAccount, reasonAccountMismatch)
	}
	incoming.Sources = refs
	return refs, accounts, valid, nil
}

func admitNewItemWrite(incoming *Item, source string) *kbwire.ItemConflict {
	_, _, _, conflict := admittedIncomingSources(incoming, source)
	return conflict
}

// admitItemWrite re-reads every target named by the incoming item inside the caller's ingestion critical section.
// It returns the fresh primary target, the account that may legally complete a legacy shell, or a permanent
// conflict. It never writes: the caller persists the normal merge and the account completion together.
func (e *Engine) admitItemWrite(tokens *itemTokens, old *Item, incoming *Item, source string, applyCompletion bool) (*Item, string, *kbwire.ItemConflict) {
	if e == nil || e.Store == nil || incoming == nil {
		return old, "", nil
	}
	fallbackIn := fallbackSourceChannel(source)
	inRefs, inAccounts, inAccountsValid, incomingConflict := admittedIncomingSources(incoming, source)
	if incomingConflict != nil {
		return old, "", incomingConflict
	}
	inChannels := sourceChannelSet(inRefs, fallbackIn)
	ordered := make([]*Item, 0, 2)
	seen := map[string]bool{}
	addID := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		if fresh, ok := e.Store.Item(incoming.Kind, id); ok {
			ordered = append(ordered, fresh)
		}
	}
	if old != nil {
		addID(old.ID)
	}
	if tokens != nil {
		// The full per-kind name index is required when several hollow shards or canonical records share a token;
		// canonicalItemByName intentionally refuses to choose one ambiguous target.
		for _, candidate := range tokens.candidates(e.Store, incoming) {
			addID(candidate.ID)
		}
	}
	names := itemLookupNames(incoming)
	if old != nil {
		names = append(names, itemLookupNames(old)...)
	}
	for _, name := range names {
		if direct, ok := e.Store.Item(incoming.Kind, name); ok {
			addID(direct.ID)
		}
		if named, ok := e.Store.canonicalItemByName(incoming.Kind, name); ok {
			addID(named.ID)
		}
	}
	if len(ordered) == 0 {
		return nil, "", nil
	}
	primary := ordered[0]

	active := larkLikeSource(source) || larkLikeSource(incoming.Source) || hasLiveKBRef(inRefs) || len(inAccounts) > 0
	for _, candidate := range ordered {
		fallbackOld := fallbackSourceChannel(e.itemSource(candidate))
		oldRefs := normalizedSourceRefs(candidate.Sources, fallbackOld)
		oldAccounts, oldAccountsValid := sourceAccountSet(oldRefs)
		if !oldAccountsValid || larkLikeSource(fallbackOld) || hasLiveKBRef(oldRefs) || len(oldAccounts) > 0 {
			active = true
		}
		for _, ref := range oldRefs {
			if larkLikeSource(ref.Channel) {
				active = true
			}
		}
	}
	if !active {
		return primary, "", nil
	}

	if len(inChannels) > 1 {
		return primary, "", itemWriteConflict(incoming, itemConflictSource, reasonCrossSource)
	}
	if !inAccountsValid || len(inAccounts) > 1 {
		return primary, "", itemWriteConflict(incoming, itemConflictAccount, reasonAccountMismatch)
	}
	incomingAccount, hasIncomingAccount := onlyAccount(inAccounts)

	complete := ""
	for _, candidate := range ordered {
		fallbackOld := fallbackSourceChannel(e.itemSource(candidate))
		oldRefs := normalizedSourceRefs(candidate.Sources, fallbackOld)
		oldChannels := sourceChannelSet(oldRefs, fallbackOld)
		if len(oldChannels) != 1 || len(inChannels) != 1 {
			return primary, "", itemWriteConflict(incoming, itemConflictSource, reasonCrossSource)
		}
		channelMatches := false
		for channel := range oldChannels {
			channelMatches = channelMatches || inChannels[channel]
		}
		if !channelMatches {
			return primary, "", itemWriteConflict(incoming, itemConflictSource, reasonCrossSource)
		}
		oldAccounts, oldAccountsValid := sourceAccountSet(oldRefs)
		if !oldAccountsValid || len(oldAccounts) > 1 {
			return primary, "", itemWriteConflict(incoming, itemConflictAccount, reasonAccountMismatch)
		}
		oldAccount, oldHasAccount := onlyAccount(oldAccounts)
		if oldHasAccount && !hasIncomingAccount {
			// An account-bound record cannot be updated by a write that omits the binding.
			return primary, "", itemWriteConflict(incoming, itemConflictAccount, reasonAccountMismatch)
		}
		if oldHasAccount && hasIncomingAccount && oldAccount != incomingAccount {
			return primary, "", itemWriteConflict(incoming, itemConflictAccount, reasonAccountMismatch)
		}
		if !oldHasAccount && hasLiveKBRef(inRefs) {
			independent := independentUpstreamRefs(inRefs)
			independentAccounts, independentValid := sourceAccountSet(independent)
			independentAccount, oneIndependent := onlyAccount(independentAccounts)
			if len(independent) == 0 || !independentValid || !oneIndependent ||
				hasIncomingAccount && independentAccount != incomingAccount {
				return primary, "", itemWriteConflict(incoming, itemConflictAccount, reasonSelfClaimShell)
			}
		}
		if candidate.ID == primary.ID && !oldHasAccount && hasIncomingAccount {
			complete = incomingAccount
		}
	}
	if complete != "" && applyCompletion {
		e.completeLegacyAccount(primary, complete, fallbackSourceChannel(e.itemSource(primary)))
	}
	return primary, complete, nil
}

// completeLegacyAccount binds every accountless ref of a still-unscoped legacy shell to the one independently
// verified upstream account. Existing non-empty accounts were checked above and are never overwritten.
func (e *Engine) completeLegacyAccount(old *Item, account, channel string) {
	if len(old.Sources) == 0 {
		owner := channel
		entry := sourceEntry
		if owner == gatewaySource {
			entry = larksyncwire.EntryGateway
		}
		old.Sources = []kbwire.SourceRef{{Channel: owner, Entry: entry, Account: account}}
		return
	}
	old.Sources = append([]kbwire.SourceRef(nil), old.Sources...)
	for i := range old.Sources {
		if strings.TrimSpace(old.Sources[i].Account) == "" {
			old.Sources[i].Account = account
		}
	}
}

// docTitleLookupAccount decides whether a title lookup may carry an account. Lark-attributed records need one
// unambiguous independent account; self write-back alone and mixed channels or accounts never produce a call.
// Non-Lark connectors without source attribution keep the original accountless lookup.
func (e *Engine) docTitleLookupAccount(it *Item, source string) (string, bool) {
	fallback := fallbackSourceChannel(source)
	refs := normalizedSourceRefs(it.Sources, fallback)
	active := larkLikeSource(source) || larkLikeSource(it.Source) || hasLiveKBRef(refs)
	channels := sourceChannelSet(refs, fallback)
	if len(channels) != 1 || !channels[fallback] {
		return "", false
	}
	for channel := range channels {
		if channel == larksyncwire.ConnectorID {
			return "", false
		}
	}
	accounts, accountsValid := sourceAccountSet(refs)
	if !accountsValid || len(accounts) > 1 {
		return "", false
	}
	account, hasAccount := onlyAccount(accounts)
	if !active {
		return account, true
	}
	if len(refs) == 0 || !hasAccount {
		return "", false
	}
	independent := independentUpstreamRefs(refs)
	independentAccounts, valid := sourceAccountSet(independent)
	independentAccount, one := onlyAccount(independentAccounts)
	if len(independent) == 0 || !valid || !one || independentAccount != account {
		return "", false
	}
	return account, true
}
