#if os(iOS)
import Foundation
import PersonaWire
import UIKit

/// The device experiment does not rewrite app.navigation, the console template or the regular tab's last place.
/// Like the assistant pick, the last explicit choice is a small preference. Drafts and scroll events are not.
@MainActor @Observable final class PhoneChatResume {
    static let setting = "labs.phoneChats"
    private let defaults: UserDefaults
    let agents: PhoneAgentVisit
    /// Unobserved mirror of `enabled` for `AppModel.protectedSessionKeys()` so cell eviction never subscribes
    /// row views to `phoneChats.enabled` (P5).
    @ObservationIgnored private(set) var enabledNow: Bool
    private(set) var enabled: Bool {
        didSet { enabledNow = enabled }
    }
    /// Only a change of this switch writes its key. An explicit opt-out still has trial
    /// preferences to invalidate when a pairing goes; an untouched device has none.
    @ObservationIgnored private(set) var hasRun: Bool

    nonisolated struct Scope: Equatable, Sendable {
        let group: String
        let account: String
        let assistant: String

        var suffix: String { "\(account).\(group.utf8.count).\(group).\(assistant)" }
        var choiceKey: String { "phoneChats.choice." + suffix }
    }

    /// No choice means follow Main, even if an old snapshot has not supplied its route yet. An explicit empty
    /// choice is the new-chat editor, not a request to pick a chat on the next refresh.
    nonisolated enum Choice: Equatable {
        case main, starter, conversation(SessionKey)

        init(saved: String?, group: String) {
            if saved == "" { self = .starter }
            else if let saved, let key = SessionKey(path: saved), key.group == group { self = .conversation(key) }
            else { self = .main }
        }

        var saved: String? {
            switch self {
            case .main: nil
            case .starter: ""
            case .conversation(let key): key.path
            }
        }
    }

    private(set) var scope: Scope?
    private(set) var bar: [String]?

    /// Only this experiment's order on this phone. Absence inherits navigation.tabs; [] is an intentional empty bar.
    func saveBar(_ order: [String], for expected: Scope) {
        guard enabled, let scope, scope == expected, order != bar else { return }
        defaults.set(order, forKey: "phoneChats.bar." + scope.suffix)
        bar = order
    }
    @ObservationIgnored private(set) var choice: Choice = .main
    @ObservationIgnored private(set) var restoring: SessionKey?
    @ObservationIgnored private var awaitingRow: SessionKey?
    @ObservationIgnored private var applying = false

    init(defaults: UserDefaults, phone: Bool) {
        self.defaults = defaults
        agents = PhoneAgentVisit(defaults: defaults)
        let isEnabled = phone && defaults.bool(forKey: Self.setting)
        enabled = isEnabled
        enabledNow = isEnabled
        hasRun = phone && defaults.object(forKey: Self.setting) != nil
    }

    @ObservationIgnored private var starters: [String: StarterDraft] = [:]
    @ObservationIgnored let starterWriter = Debouncer()
    @ObservationIgnored private var edited: [String: StarterDraft] = [:]

    /// The editor exists before the first send gives it a SessionKey. Read once on the cache queue;
    /// a slow read must never replace typing, including typing the person has since erased.
    func starter(in scope: Scope, folder: URL?) -> StarterDraft {
        let owner = scope.suffix
        if let draft = starters[owner] { return draft }
        let id = "phone-starter-" + DeviceCredentialTrade.fingerprint(owner)
        let draft = StarterDraft()
        starters[owner] = draft
        let generation = draft.generation
        CacheWrites.enqueue { [weak draft] in
            let saved = StateCache.load(id, as: String.self, in: folder)
            Task { @MainActor [weak draft] in
                if let saved { draft?.restore(saved, for: generation) }
            }
        }
        draft.didEdit = { [weak self, weak draft] _ in
            guard let self, let draft else { return }
            edited[id] = draft
            starterWriter.run { [weak self] in
                guard let self else { return }
                for (key, value) in edited {
                    if !value.text.isEmpty { StateCache.saveIfChanged(key, value.text, in: folder) }
                    else { StateCache.removeInWriteOrder(key, in: folder) }
                }
                edited.removeAll()
            }
        }
        return draft
    }

    /// A different pairing may reuse the default group and the same session paths. Keep the departing
    /// account's unsent content under its own key, not in the next pairing's composer.
    /// `revision` is a strictly increasing per-`(group, account)` version number; a snapshot with a higher
    /// revision is a complete authoritative state for that `(group, account)`, including explicit empty maps.
    nonisolated struct SavedInputs: Codable, Sendable {
        var drafts: [SessionKey: String]
        var contexts: [SessionKey: [ContextRef]]
        var comments: [SessionKey: [MessageComment]]
        var revision: UInt64? = nil

        var isEmpty: Bool { drafts.isEmpty && contexts.isEmpty && comments.isEmpty }
    }

    nonisolated struct EditedInputs: Sendable {
        var drafts: Set<SessionKey> = []
        var contexts: Set<SessionKey> = []
        var comments: Set<SessionKey> = []

        var isEmpty: Bool { drafts.isEmpty && contexts.isEmpty && comments.isEmpty }
    }

    private struct PendingReplacement {
        let id = UUID()
        let account: String
        var edited = EditedInputs()
        var task: Task<Void, Never>?
    }

    @ObservationIgnored private var replacements: [String: PendingReplacement] = [:]

    var replacement: Task<Void, Never>? {
        let tasks = replacements.values.compactMap(\.task)
        if tasks.isEmpty { return nil }
        if tasks.count == 1 { return tasks[0] }
        return Task {
            for task in tasks { await task.value }
        }
    }

    var hasPendingReplacement: Bool { !replacements.isEmpty }
    var pendingReplacementGroups: Set<String> { Set(replacements.keys) }
    func hasPendingReplacement(in group: String) -> Bool { replacements[group] != nil }

    func noteDraftEdit(in key: SessionKey) {
        if !replacements.isEmpty { replacements[key.group]?.edited.drafts.insert(key) }
    }

    func noteContextEdit(in key: SessionKey) {
        if !replacements.isEmpty { replacements[key.group]?.edited.contexts.insert(key) }
    }

    func noteCommentEdit(in key: SessionKey) {
        if !replacements.isEmpty { replacements[key.group]?.edited.comments.insert(key) }
    }

    func cancelReplacements() {
        for entry in replacements.values { entry.task?.cancel() }
        replacements.removeAll()
    }

    func forgetRemovedGroup(_ group: String, in folder: URL?) {
        replacements.removeValue(forKey: group)?.task?.cancel()
    }

    nonisolated static func inputsName(group: String, account: String) -> String {
        "phone-inputs-" + DeviceCredentialTrade.fingerprint("\(group.utf8.count).\(group).\(account)")
    }

    nonisolated private static func legacyInputsName(account: String) -> String {
        "phone-inputs-" + DeviceCredentialTrade.fingerprint(account)
    }

    nonisolated private static func filteredInputs(_ inputs: SavedInputs, group: String) -> SavedInputs {
        SavedInputs(
            drafts: inputs.drafts.filter { $0.key.group == group && !$0.value.isEmpty },
            contexts: inputs.contexts.filter { $0.key.group == group && !$0.value.isEmpty },
            comments: inputs.comments.filter { $0.key.group == group && !$0.value.isEmpty },
            revision: inputs.revision
        )
    }

    nonisolated private static func loadSavedInputs(group: String, account: String, in folder: URL?) -> SavedInputs? {
        let scoped = inputsName(group: group, account: account)
        if let saved = StateCache.load(scoped, as: SavedInputs.self, in: folder) {
            return filteredInputs(saved, group: group)
        }
        let legacy = legacyInputsName(account: account)
        guard let saved = StateCache.load(legacy, as: SavedInputs.self, in: folder) else { return nil }
        return filteredInputs(saved, group: group)
    }

    nonisolated private static func stripGroupFromLegacy(_ group: String, account: String, in folder: URL?) {
        let legacy = legacyInputsName(account: account)
        guard var saved = StateCache.load(legacy, as: SavedInputs.self, in: folder) else { return }
        let before = saved.drafts.count + saved.contexts.count + saved.comments.count
        saved.drafts = saved.drafts.filter { $0.key.group != group }
        saved.contexts = saved.contexts.filter { $0.key.group != group }
        saved.comments = saved.comments.filter { $0.key.group != group }
        if saved.isEmpty {
            StateCache.removeNow(legacy, in: folder)
        } else if saved.drafts.count + saved.contexts.count + saved.comments.count != before {
            StateCache.saveNow(legacy, saved, in: folder)
        }
    }

    /// Computes the next strictly increasing revision for `(group, account)` above any revision present
    /// in its dedicated snapshot or in any of the three generic files.
    nonisolated private static func nextRevision(
        group: String,
        account: String,
        existingStash: SavedInputs?,
        diskDrafts: [SavedDraft],
        diskContexts: [SavedContexts],
        diskComments: [SavedComments]
    ) -> UInt64 {
        var maxRev: UInt64 = existingStash?.revision ?? 0
        for r in diskDrafts where r.key.group == group && r.owner == account { maxRev = max(maxRev, r.revision ?? 0) }
        for r in diskContexts where r.key.group == group && r.owner == account { maxRev = max(maxRev, r.revision ?? 0) }
        for r in diskComments where r.key.group == group && r.owner == account { maxRev = max(maxRev, r.revision ?? 0) }
        return maxRev + 1
    }

    /// Extracts one `(group, account)`'s coherent snapshot from the three generic files and its dedicated
    /// `phone-inputs-` file (if any), never splicing fields across different revisions:
    /// - If a versioned dedicated snapshot exists with `revision >= maxGenericRevision` (including an explicit
    ///   empty snapshot), that single-file snapshot is authoritative in full.
    /// - If the generic files contain a strictly higher revision (meaning a newer commit started or completed
    ///   after an older stash), only records matching that highest revision are kept; if all three generic
    ///   files have finished moving past an older stash, the older stash is never used to backfill empty fields.
    /// - Legacy unversioned files (`revision == nil` on both sides) fall back to existing compatible merge.
    nonisolated private static func resolveOwnerSnapshot(
        group: String,
        account: String,
        genericDrafts: [SavedDraft],
        genericContexts: [SavedContexts],
        genericComments: [SavedComments],
        stash: SavedInputs?
    ) -> (inputs: SavedInputs, maxRevision: UInt64, usedStash: Bool) {
        let gDrafts = genericDrafts.filter { $0.key.group == group && $0.owner == account && !$0.text.isEmpty }
        let gContexts = genericContexts.filter { $0.key.group == group && $0.owner == account && !$0.refs.isEmpty }
        let gComments = genericComments.filter { $0.key.group == group && $0.owner == account && !$0.comments.isEmpty }

        var maxGenericRev: UInt64 = 0
        for r in gDrafts { maxGenericRev = max(maxGenericRev, r.revision ?? 0) }
        for r in gContexts { maxGenericRev = max(maxGenericRev, r.revision ?? 0) }
        for r in gComments { maxGenericRev = max(maxGenericRev, r.revision ?? 0) }

        let stashRev = stash?.revision ?? 0

        // Case 1: Dedicated single-file snapshot has an explicit revision >= every generic record for this owner.
        // That includes:
        // - Departure cut after writing stash(rev N) before rewriting generic files (which still hold rev < N).
        // - Return/normal-write cut after writing staging stash(rev N) while generic files hold 0/1/2/3 files of rev N.
        // - Explicit empty snapshot(rev N) after clearing all fields.
        if let stash, stashRev > 0, stashRev >= maxGenericRev {
            return (stash, stashRev, true)
        }

        // Case 2: Generic files hold a strictly newer explicit revision than any stash (e.g., stash was already
        // removed or is stale). Take only records at `maxGenericRev` so a partial write never mixes revisions.
        if maxGenericRev > 0 {
            var d: [SessionKey: String] = [:]
            var c: [SessionKey: [ContextRef]] = [:]
            var m: [SessionKey: [MessageComment]] = [:]
            for r in gDrafts where (r.revision ?? 0) == maxGenericRev && d[r.key] == nil { d[r.key] = r.text }
            for r in gContexts where (r.revision ?? 0) == maxGenericRev && c[r.key] == nil { c[r.key] = r.refs }
            for r in gComments where (r.revision ?? 0) == maxGenericRev && m[r.key] == nil { m[r.key] = r.comments }
            return (SavedInputs(drafts: d, contexts: c, comments: m, revision: maxGenericRev), maxGenericRev, false)
        }

        // Case 3: Both generic records and stash are unversioned (legacy compatibility).
        var d: [SessionKey: String] = [:]
        var c: [SessionKey: [ContextRef]] = [:]
        var m: [SessionKey: [MessageComment]] = [:]
        for r in gDrafts where d[r.key] == nil { d[r.key] = r.text }
        for r in gContexts where c[r.key] == nil { c[r.key] = r.refs }
        for r in gComments where m[r.key] == nil { m[r.key] = r.comments }
        if let stash {
            if !stash.isEmpty {
                d.merge(stash.drafts) { current, _ in current }
                c.merge(stash.contexts) { current, _ in current }
                m.merge(stash.comments) { current, _ in current }
            }
            return (SavedInputs(drafts: d, contexts: c, comments: m, revision: nil), 0, true)
        }
        return (SavedInputs(drafts: d, contexts: c, comments: m, revision: nil), 0, false)
    }

    /// Writes a versioned single-file snapshot for each active non-pending `(group, account)` first,
    /// then updates the three generic files with matching revisions, and deletes the staging snapshot
    /// only after all three generic files succeed.
    /// Groups whose single-file staging write fails are added to `preserveGroups` so their previous
    /// complete generic records on disk stay intact instead of exposing a half-written new revision.
    /// Called on `CacheWrites` only.
    @discardableResult
    nonisolated static func commitActiveComposerSnapshotsNow(
        drafts: [SessionKey: String],
        contexts: [SessionKey: [ContextRef]],
        comments: [SessionKey: [MessageComment]],
        owners: [String: String],
        pendingGroups: Set<String> = [],
        in folder: URL?
    ) -> Bool {
        guard !owners.isEmpty else {
            return AppModel.saveDraftsIfChangedNow(drafts, owners: owners, in: folder)
                && AppModel.saveContextsIfChangedNow(contexts, owners: owners, in: folder)
                && AppModel.saveCommentsIfChangedNow(comments, owners: owners, in: folder)
        }
        let diskDrafts = AppModel.savedDraftRecords(in: folder)
        let diskContexts = AppModel.savedContextRecords(in: folder)
        let diskComments = AppModel.savedCommentRecords(in: folder)

        var revisions: [String: UInt64] = [:]
        var staged: [(group: String, account: String, file: String)] = []
        var preserve = pendingGroups
        var allStaged = true

        for (group, account) in owners where !pendingGroups.contains(group) {
            let groupDrafts = drafts.filter { $0.key.group == group && !$0.value.isEmpty }
            let groupContexts = contexts.filter { $0.key.group == group && !$0.value.isEmpty }
            let groupComments = comments.filter { $0.key.group == group && !$0.value.isEmpty }

            let existingStash = loadSavedInputs(group: group, account: account, in: folder)
            let resolved = resolveOwnerSnapshot(
                group: group, account: account,
                genericDrafts: diskDrafts, genericContexts: diskContexts, genericComments: diskComments,
                stash: existingStash
            )
            let unchanged = resolved.inputs.drafts == groupDrafts
                && resolved.inputs.contexts == groupContexts
                && resolved.inputs.comments == groupComments
                && existingStash == nil
                && resolved.maxRevision > 0
                && !diskDrafts.contains { $0.key.group == group && $0.owner == nil }
                && !diskContexts.contains { $0.key.group == group && $0.owner == nil }
                && !diskComments.contains { $0.key.group == group && $0.owner == nil }
            if unchanged {
                preserve.insert(group)
                continue
            }

            let rev = nextRevision(
                group: group, account: account,
                existingStash: existingStash,
                diskDrafts: diskDrafts, diskContexts: diskContexts, diskComments: diskComments
            )
            let file = inputsName(group: group, account: account)
            let snapshot = SavedInputs(drafts: groupDrafts, contexts: groupContexts, comments: groupComments, revision: rev)
            if StateCache.saveNow(file, snapshot, in: folder) {
                stripGroupFromLegacy(group, account: account, in: folder)
                revisions[group] = rev
                staged.append((group: group, account: account, file: file))
            } else {
                // Staging failed: keep this group's previous complete generic records untouched on disk
                // rather than exposing a partial new revision across the three generic files.
                allStaged = false
                preserve.insert(group)
            }
        }

        if staged.isEmpty {
            return allStaged
        }

        let wrote = AppModel.saveDraftsNow(
                drafts, owners: owners, revisions: revisions,
                preserveForeignOwners: true, preserveGroups: preserve,
                existingRecords: diskDrafts, in: folder
            )
            && AppModel.saveContextsNow(
                contexts, owners: owners, revisions: revisions,
                preserveForeignOwners: true, preserveGroups: preserve,
                existingRecords: diskContexts, in: folder
            )
            && AppModel.saveCommentsNow(
                comments, owners: owners, revisions: revisions,
                preserveForeignOwners: true, preserveGroups: preserve,
                existingRecords: diskComments, in: folder
            )
        if wrote {
            for item in staged {
                StateCache.removeNow(item.file, in: folder)
                stripGroupFromLegacy(item.group, account: item.account, in: folder)
            }
        }
        return allStaged && wrote
    }

    /// Single ordered on-disk reconciliation rule for persisted generic composer files (`drafts`,
    /// `composer-contexts`, `composer-comments`) and per-`(group, account)` `phone-inputs-` snapshots:
    /// - Legacy untagged records (`owner == nil`) consult `legacyOwners[group]` first:
    ///   - `legacyOwners[group] == ""` (whole group explicitly removed): dropped without leaving a stash.
    ///   - `legacyOwners[group] == oldAccount` (`!= currentAccounts[group]`): attributed to `oldAccount` and
    ///     quarantined into `oldAccount`'s versioned stash, never adopted by the successor.
    ///   - Otherwise, if `currentAccounts[group]` is known, adopted under `currentAccounts[group]`.
    /// - Tagged records whose explicit `owner` disagrees with `currentAccounts[group]` are excluded from active state
    ///   and resolved by version against any existing `phone-inputs-` stash for `(group, owner)` so an older generic
    ///   copy never overwrites a newer versioned stash (including an explicit empty stash).
    /// - Active `(group, account)` state is resolved as one coherent versioned snapshot between the three generic
    ///   files and any existing `phone-inputs-` file for `(group, account)`: partial writes across the three files
    ///   never splice fields from two different revisions, and explicit clears stay empty.
    /// - Generic files are rewritten only after outgoing stashes succeed; on stash write failure, the departing
    ///   account's tagged records stay in the generic files as the sole durable copy while excluded from active state.
    nonisolated struct ReconciledDiskInputs: Sendable {
        var drafts: [SessionKey: String]
        var contexts: [SessionKey: [ContextRef]]
        var comments: [SessionKey: [MessageComment]]
        var mismatchedKeys: Set<SessionKey>
        var stashSucceeded: Bool
        var genericWriteSucceeded: Bool
        var restoredStashTargets: [(group: String, account: String)]
        var revisions: [String: UInt64]
    }

    nonisolated static func reconcileDiskInputs(
        drafts: [SavedDraft],
        contexts: [SavedContexts],
        comments: [SavedComments],
        currentAccounts: [String: String],
        legacyOwners: [String: String] = [:],
        skipQuarantineGroups: Set<String> = [],
        skipRestoreGroups: Set<String> = [],
        rewriteGenericFiles: Bool = true,
        in folder: URL?
    ) -> ReconciledDiskInputs {
        struct StashOwner: Hashable { let group: String; let account: String }

        // Normalize effective owner for every record, honoring `legacyOwners` for untagged legacy files.
        var normDrafts: [SavedDraft] = []
        var normContexts: [SavedContexts] = []
        var normComments: [SavedComments] = []
        var mismatchedKeys: Set<SessionKey> = []
        var untaggedAdopted = false
        var untaggedDropped = false
        var foreignOwners: Set<StashOwner> = []

        func effectiveOwner(group: String, rawOwner: String?) -> (owner: String?, drop: Bool, adoptedUntagged: Bool) {
            if let raw = rawOwner, !raw.isEmpty {
                return (raw, false, false)
            }
            if let legacy = legacyOwners[group] {
                if legacy.isEmpty { return (nil, true, false) }
                return (legacy, false, false)
            }
            if let cur = currentAccounts[group] {
                return (cur, false, true)
            }
            return (nil, false, false)
        }

        for item in drafts where !item.text.isEmpty {
            let eff = effectiveOwner(group: item.key.group, rawOwner: item.owner)
            if eff.drop {
                mismatchedKeys.insert(item.key)
                untaggedDropped = true
                continue
            }
            if eff.adoptedUntagged { untaggedAdopted = true }
            let stamped = SavedDraft(key: item.key, text: item.text, owner: eff.owner, revision: item.revision)
            if let owner = eff.owner, currentAccounts[item.key.group] != owner {
                mismatchedKeys.insert(item.key)
                if currentAccounts[item.key.group] != nil, !skipQuarantineGroups.contains(item.key.group) {
                    foreignOwners.insert(StashOwner(group: item.key.group, account: owner))
                }
            }
            normDrafts.append(stamped)
        }
        for item in contexts where !item.refs.isEmpty {
            let eff = effectiveOwner(group: item.key.group, rawOwner: item.owner)
            if eff.drop {
                mismatchedKeys.insert(item.key)
                untaggedDropped = true
                continue
            }
            if eff.adoptedUntagged { untaggedAdopted = true }
            let stamped = SavedContexts(key: item.key, refs: item.refs, owner: eff.owner, revision: item.revision)
            if let owner = eff.owner, currentAccounts[item.key.group] != owner {
                mismatchedKeys.insert(item.key)
                if currentAccounts[item.key.group] != nil, !skipQuarantineGroups.contains(item.key.group) {
                    foreignOwners.insert(StashOwner(group: item.key.group, account: owner))
                }
            }
            normContexts.append(stamped)
        }
        for item in comments where !item.comments.isEmpty {
            let eff = effectiveOwner(group: item.key.group, rawOwner: item.owner)
            if eff.drop {
                mismatchedKeys.insert(item.key)
                untaggedDropped = true
                continue
            }
            if eff.adoptedUntagged { untaggedAdopted = true }
            let stamped = SavedComments(key: item.key, comments: item.comments, owner: eff.owner, revision: item.revision)
            if let owner = eff.owner, currentAccounts[item.key.group] != owner {
                mismatchedKeys.insert(item.key)
                if currentAccounts[item.key.group] != nil, !skipQuarantineGroups.contains(item.key.group) {
                    foreignOwners.insert(StashOwner(group: item.key.group, account: owner))
                }
            }
            normComments.append(stamped)
        }

        // Resolve each active `(group, account)` coherently from generic files + any dedicated snapshot.
        var keptDrafts: [SessionKey: String] = [:]
        var keptContexts: [SessionKey: [ContextRef]] = [:]
        var keptComments: [SessionKey: [MessageComment]] = [:]
        var revisions: [String: UInt64] = [:]
        var restoredStashTargets: [(group: String, account: String)] = []
        var activeRevisionMismatch = false

        // Keep any untagged records whose group isn't in `currentAccounts` (e.g. unpaired test folder).
        for r in normDrafts where r.owner == nil && keptDrafts[r.key] == nil { keptDrafts[r.key] = r.text }
        for r in normContexts where r.owner == nil && keptContexts[r.key] == nil { keptContexts[r.key] = r.refs }
        for r in normComments where r.owner == nil && keptComments[r.key] == nil { keptComments[r.key] = r.comments }

        for (group, account) in currentAccounts {
            let stash = skipRestoreGroups.contains(group) ? nil : loadSavedInputs(group: group, account: account, in: folder)
            let resolved = resolveOwnerSnapshot(
                group: group, account: account,
                genericDrafts: normDrafts, genericContexts: normContexts, genericComments: normComments,
                stash: stash
            )
            for (k, v) in resolved.inputs.drafts where !v.isEmpty { keptDrafts[k] = v }
            for (k, v) in resolved.inputs.contexts where !v.isEmpty { keptContexts[k] = v }
            for (k, v) in resolved.inputs.comments where !v.isEmpty { keptComments[k] = v }

            let rev = resolved.maxRevision > 0 ? resolved.maxRevision : 1
            revisions[group] = rev

            if stash != nil {
                restoredStashTargets.append((group: group, account: account))
            }
            // Detect partial write across the three generic files (e.g. mixed revisions or unversioned active records).
            let hasOtherRev = normDrafts.contains { $0.key.group == group && $0.owner == account && ($0.revision ?? 0) != rev }
                || normContexts.contains { $0.key.group == group && $0.owner == account && ($0.revision ?? 0) != rev }
                || normComments.contains { $0.key.group == group && $0.owner == account && ($0.revision ?? 0) != rev }
            if hasOtherRev { activeRevisionMismatch = true }
        }

        // Quarantine foreign-owner records safely: if a versioned stash already exists with revision >= generic records,
        // keep that newer stash intact (never let stale generic records overwrite a newer departure stash or explicit clear).
        var stashSucceeded = true
        var failedDrafts: [SavedDraft] = []
        var failedContexts: [SavedContexts] = []
        var failedComments: [SavedComments] = []

        for target in foreignOwners {
            let existingStash = loadSavedInputs(group: target.group, account: target.account, in: folder)
            let resolved = resolveOwnerSnapshot(
                group: target.group, account: target.account,
                genericDrafts: normDrafts, genericContexts: normContexts, genericComments: normComments,
                stash: existingStash
            )
            // If `existingStash` was already strictly authoritative (versioned and >= generic records),
            // it is already durably on disk — no rewrite needed and nothing can be lost.
            if let existingStash, let sRev = existingStash.revision, sRev > 0, resolved.usedStash, sRev == resolved.maxRevision {
                continue
            }
            let file = inputsName(group: target.group, account: target.account)
            let nextRev = max(resolved.maxRevision, 1)
            var toSave = resolved.inputs
            toSave.revision = nextRev
            if StateCache.saveNow(file, toSave, in: folder) {
                stripGroupFromLegacy(target.group, account: target.account, in: folder)
            } else {
                stashSucceeded = false
                for (k, v) in toSave.drafts where !v.isEmpty {
                    failedDrafts.append(SavedDraft(key: k, text: v, owner: target.account, revision: nextRev))
                }
                for (k, v) in toSave.contexts where !v.isEmpty {
                    failedContexts.append(SavedContexts(key: k, refs: v, owner: target.account, revision: nextRev))
                }
                for (k, v) in toSave.comments where !v.isEmpty {
                    failedComments.append(SavedComments(key: k, comments: v, owner: target.account, revision: nextRev))
                }
            }
        }

        var genericWriteSucceeded = true
        let needsRewrite = rewriteGenericFiles
            && (!mismatchedKeys.isEmpty || untaggedAdopted || untaggedDropped || !restoredStashTargets.isEmpty || activeRevisionMismatch)
        if needsRewrite {
            let wrote = AppModel.saveDraftsNow(keptDrafts, owners: currentAccounts, revisions: revisions, preserving: failedDrafts, in: folder)
                && AppModel.saveContextsNow(keptContexts, owners: currentAccounts, revisions: revisions, preserving: failedContexts, in: folder)
                && AppModel.saveCommentsNow(keptComments, owners: currentAccounts, revisions: revisions, preserving: failedComments, in: folder)
            genericWriteSucceeded = wrote
            if wrote {
                for target in restoredStashTargets {
                    StateCache.removeNow(inputsName(group: target.group, account: target.account), in: folder)
                    stripGroupFromLegacy(target.group, account: target.account, in: folder)
                }
            }
        }

        return ReconciledDiskInputs(
            drafts: keptDrafts,
            contexts: keptContexts,
            comments: keptComments,
            mismatchedKeys: mismatchedKeys,
            stashSucceeded: stashSucceeded,
            genericWriteSucceeded: genericWriteSucceeded,
            restoredStashTargets: restoredStashTargets,
            revisions: revisions
        )
    }

    /// Ensures any existing untagged generic composer files on disk are stamped with their current
    /// owner accounts once the phone trial is turned on.
    func tagLegacyInputsOnEnable(in model: AppModel) {
        guard hasRun, !model.registryUnreadable else { return }
        let folder = model.stateFolder
        let currentAccounts = model.phonePrimaryAccountsNow
        guard !currentAccounts.isEmpty else { return }
        if model.bootDraftsLoaded {
            model.saveDrafts()
            model.saveContexts()
            model.saveComments()
            model.flushDraftCaches()
        } else {
            let legacyOwners = model.pendingLegacyInputOwners
            CacheWrites.enqueue {
                _ = Self.reconcileDiskInputs(
                    drafts: AppModel.savedDraftRecords(in: folder),
                    contexts: AppModel.savedContextRecords(in: folder),
                    comments: AppModel.savedCommentRecords(in: folder),
                    currentAccounts: currentAccounts,
                    legacyOwners: legacyOwners,
                    in: folder
                )
            }
        }
    }

    /// Processes one or more primary pairing changes atomically across groups:
    /// 1. Separate every changed group in memory first (cancelling prior tasks, taking/clearing cells & attachments).
    /// 2. Queue outgoing versioned stashes / removals and one unified generic-file write on `CacheWrites` (retaining
    ///    tagged records in the generic files if a departing stash cannot be written).
    /// 3. Start per-group async restore tasks for groups that received a replacement account, committing the merged
    ///    post-restore state as a single versioned snapshot before updating the three generic files and removing it.
    func changedPairings(_ changes: [(group: String, oldAccount: String?, nextAccount: String?)], in model: AppModel) {
        guard hasRun, !changes.isEmpty else { return }
        let folder = model.stateFolder

        nonisolated struct PreparedGroup: Sendable {
            let group: String
            let oldAccount: String?
            let nextAccount: String?
            let pendingForOld: Bool
            let priorEdited: EditedInputs
            let taken: AppModel.TakenPhoneInputs
        }

        // Phase 1: detach every changed group from live composer state BEFORE any disk flush runs, so a
        // simultaneous multi-group transition never writes another departing group's old text under its new owner.
        var preparedList: [PreparedGroup] = []
        for change in changes where change.oldAccount != change.nextAccount {
            let prior = replacements.removeValue(forKey: change.group)
            prior?.task?.cancel()
            let taken = model.takePhoneInputsForReplacement(in: change.group)
            preparedList.append(PreparedGroup(
                group: change.group,
                oldAccount: change.oldAccount,
                nextAccount: change.nextAccount,
                pendingForOld: change.oldAccount != nil && prior?.account == change.oldAccount,
                priorEdited: prior?.edited ?? EditedInputs(),
                taken: taken
            ))
        }
        guard !preparedList.isEmpty else { return }
        let prepared = preparedList

        // Phase 2: enqueue outgoing stashes/removals on the serial `CacheWrites` queue, then flush generic files once.
        let currentOwners = model.persistedComposerOwners
        let legacyOwners = model.pendingLegacyInputOwners
        let changedGroups = Set(prepared.map(\.group))
        let otherPendingGroups = Set(replacements.keys).subtracting(changedGroups)

        CacheWrites.enqueue { [weak model] in
            let diskDrafts = AppModel.savedDraftRecords(in: folder)
            let diskContexts = AppModel.savedContextRecords(in: folder)
            let diskComments = AppModel.savedCommentRecords(in: folder)

            // Carry forward any prior foreign-owner records still living on disk for still-present groups
            // (including the incoming `nextAccount` whose previous outgoing stash failed, so Phase 3 can read it back).
            let removedGroups = Set(prepared.filter { $0.nextAccount == nil }.map(\.group))
            let departingOwners = Set(prepared.compactMap { item -> String? in
                guard let old = item.oldAccount else { return nil }
                return "\(item.group.utf8.count).\(item.group).\(old)"
            })
            func keepExistingRecord(group: String, owner: String?) -> Bool {
                guard let recOwner = owner, !recOwner.isEmpty, !removedGroups.contains(group),
                      currentOwners[group] != nil else { return false }
                return !departingOwners.contains("\(group.utf8.count).\(group).\(recOwner)")
                    && (changedGroups.contains(group) || recOwner != currentOwners[group])
            }
            var failedDrafts = diskDrafts.filter { !$0.text.isEmpty && keepExistingRecord(group: $0.key.group, owner: $0.owner) }
            var failedContexts = diskContexts.filter { !$0.refs.isEmpty && keepExistingRecord(group: $0.key.group, owner: $0.owner) }
            var failedComments = diskComments.filter { !$0.comments.isEmpty && keepExistingRecord(group: $0.key.group, owner: $0.owner) }

            for item in prepared {
                if let oldAccount = item.oldAccount, item.nextAccount != nil {
                    let previous = Self.inputsName(group: item.group, account: oldAccount)
                    let pending = item.pendingForOld
                    let touched = item.priorEdited
                    let existingStash = Self.loadSavedInputs(group: item.group, account: oldAccount, in: folder)
                    var snapshot = item.taken.inputs
                    if item.taken.needsBootDisk {
                        // Resolve oldAccount's coherent pre-boot disk snapshot (honoring any newer stash or
                        // untagged legacy records belonging to oldAccount) before filling untouched fields.
                        let effectiveLegacy = legacyOwners[item.group]
                        let oldOwnsUntagged = effectiveLegacy == nil || effectiveLegacy == oldAccount
                        let oldGenericDrafts = diskDrafts.compactMap { row -> SavedDraft? in
                            guard row.key.group == item.group, !row.text.isEmpty else { return nil }
                            if row.owner == oldAccount { return row }
                            if row.owner == nil, oldOwnsUntagged { return SavedDraft(key: row.key, text: row.text, owner: oldAccount, revision: row.revision) }
                            return nil
                        }
                        let oldGenericContexts = diskContexts.compactMap { row -> SavedContexts? in
                            guard row.key.group == item.group, !row.refs.isEmpty else { return nil }
                            if row.owner == oldAccount { return row }
                            if row.owner == nil, oldOwnsUntagged { return SavedContexts(key: row.key, refs: row.refs, owner: oldAccount, revision: row.revision) }
                            return nil
                        }
                        let oldGenericComments = diskComments.compactMap { row -> SavedComments? in
                            guard row.key.group == item.group, !row.comments.isEmpty else { return nil }
                            if row.owner == oldAccount { return row }
                            if row.owner == nil, oldOwnsUntagged { return SavedComments(key: row.key, comments: row.comments, owner: oldAccount, revision: row.revision) }
                            return nil
                        }
                        let resolved = Self.resolveOwnerSnapshot(
                            group: item.group, account: oldAccount,
                            genericDrafts: oldGenericDrafts, genericContexts: oldGenericContexts, genericComments: oldGenericComments,
                            stash: existingStash
                        )
                        for (k, v) in resolved.inputs.drafts
                        where !item.taken.bootTouched.drafts.contains(k) && !v.isEmpty && snapshot.drafts[k] == nil {
                            snapshot.drafts[k] = v
                        }
                        for (k, v) in resolved.inputs.contexts
                        where !item.taken.bootTouched.contexts.contains(k) && !v.isEmpty && snapshot.contexts[k] == nil {
                            snapshot.contexts[k] = v
                        }
                        for (k, v) in resolved.inputs.comments
                        where !item.taken.bootTouched.comments.contains(k) && !v.isEmpty && snapshot.comments[k] == nil {
                            snapshot.comments[k] = v
                        }
                    }
                    if pending {
                        // Switching away while restore for `oldAccount` was still pending: resolve `oldAccount`'s
                        // coherent persisted snapshot (stash or retained generic records) without losing untouched
                        // sessions, while honoring edits/clears made during the pending window.
                        let resolvedOld = Self.resolveOwnerSnapshot(
                            group: item.group, account: oldAccount,
                            genericDrafts: diskDrafts, genericContexts: diskContexts, genericComments: diskComments,
                            stash: existingStash
                        )
                        let older = resolvedOld.inputs
                        snapshot.drafts.merge(older.drafts.filter { !touched.drafts.contains($0.key) }) { current, _ in current }
                        snapshot.contexts.merge(older.contexts.filter { !touched.drafts.contains($0.key) && !touched.contexts.contains($0.key) }) { current, _ in current }
                        snapshot.comments.merge(older.comments.filter { !touched.drafts.contains($0.key) && !touched.comments.contains($0.key) }) { current, _ in current }
                    }
                    let rev = Self.nextRevision(
                        group: item.group, account: oldAccount,
                        existingStash: existingStash,
                        diskDrafts: diskDrafts, diskContexts: diskContexts, diskComments: diskComments
                    )
                    snapshot.revision = rev
                    if StateCache.saveNow(previous, snapshot, in: folder) {
                        Self.stripGroupFromLegacy(item.group, account: oldAccount, in: folder)
                    } else if !snapshot.isEmpty {
                        // Outgoing stash failed: keep tagged versioned records in generic files so the sole durable copy is never lost.
                        for (k, v) in snapshot.drafts where !v.isEmpty { failedDrafts.append(SavedDraft(key: k, text: v, owner: oldAccount, revision: rev)) }
                        for (k, v) in snapshot.contexts where !v.isEmpty { failedContexts.append(SavedContexts(key: k, refs: v, owner: oldAccount, revision: rev)) }
                        for (k, v) in snapshot.comments where !v.isEmpty { failedComments.append(SavedComments(key: k, comments: v, owner: oldAccount, revision: rev)) }
                    }
                } else if let oldAccount = item.oldAccount {
                    // Whole-group removal (disconnect / unpair / regroup away): clear stash without leaving recoverable copy.
                    let previous = Self.inputsName(group: item.group, account: oldAccount)
                    StateCache.removeNow(previous, in: folder)
                    Self.stripGroupFromLegacy(item.group, account: oldAccount, in: folder)
                }
            }

            // Write generic files once after all changed groups are separated.
            // Preserve every unchanged group's existing disk records as-is so another group's still-debounced
            // in-memory edits are never piggybacked onto the generic files under an old revision without a full snapshot.
            let unchangedGroups = Set(currentOwners.keys).subtracting(changedGroups).union(otherPendingGroups)
            let wrote = AppModel.saveDraftsNow(
                    [:], owners: currentOwners, revisions: [:],
                    preserving: failedDrafts, preserveGroups: unchangedGroups,
                    existingRecords: diskDrafts, in: folder
                )
                && AppModel.saveContextsNow(
                    [:], owners: currentOwners, revisions: [:],
                    preserving: failedContexts, preserveGroups: unchangedGroups,
                    existingRecords: diskContexts, in: folder
                )
                && AppModel.saveCommentsNow(
                    [:], owners: currentOwners, revisions: [:],
                    preserving: failedComments, preserveGroups: unchangedGroups,
                    existingRecords: diskComments, in: folder
                )
            if wrote {
                Task { @MainActor [weak model] in
                    model?.clearPersistedLegacyInputOwnersIfNeeded()
                }
            }
        }
        CacheWrites.hurry()

        // Phase 3: schedule per-group async restore for each group that has a replacement account.
        for item in prepared {
            guard let nextAccount = item.nextAccount else { continue }
            let group = item.group
            let target = Self.inputsName(group: group, account: nextAccount)
            var entry = PendingReplacement(account: nextAccount)
            let id = entry.id
            entry.task = Task { [weak self, weak model] in
                let inputs: SavedInputs? = await withCheckedContinuation { continuation in
                    CacheWrites.enqueue {
                        let stash = Self.loadSavedInputs(group: group, account: nextAccount, in: folder)
                        let diskD = AppModel.savedDraftRecords(in: folder)
                        let diskC = AppModel.savedContextRecords(in: folder)
                        let diskM = AppModel.savedCommentRecords(in: folder)
                        let hasGeneric = diskD.contains { $0.key.group == group && $0.owner == nextAccount && !$0.text.isEmpty }
                            || diskC.contains { $0.key.group == group && $0.owner == nextAccount && !$0.refs.isEmpty }
                            || diskM.contains { $0.key.group == group && $0.owner == nextAccount && !$0.comments.isEmpty }
                        guard stash != nil || hasGeneric else {
                            continuation.resume(returning: nil)
                            return
                        }
                        let resolved = Self.resolveOwnerSnapshot(
                            group: group, account: nextAccount,
                            genericDrafts: diskD, genericContexts: diskC, genericComments: diskM,
                            stash: stash
                        )
                        continuation.resume(returning: resolved.inputs)
                    }
                }
                guard let self, !Task.isCancelled, self.replacements[group]?.id == id else { return }
                let edited = self.replacements.removeValue(forKey: group)?.edited ?? EditedInputs()
                guard let model, model.phoneAccount(in: group) == nextAccount else { return }
                // Even when the incoming account had no prior saved inputs on disk (`inputs == nil`),
                // edits or explicit clears made during the pending restore window must still be committed
                // because any debounced save/flush fired while pending skipped this group.
                guard inputs != nil || !edited.isEmpty else { return }
                if let inputs, !inputs.isEmpty {
                    model.restorePhoneInputs(inputs, group: group, excluding: edited)
                }
                let persistedDrafts = model.draftStorage.filter { $0.key.group == group && !$0.value.isEmpty }
                let persistedContexts = model.composerContexts.filter { $0.key.group == group && !$0.value.isEmpty }
                let persistedComments = model.composerComments.filter { $0.key.group == group && !$0.value.isEmpty }
                let owners = model.persistedComposerOwners
                let bootLoadedNow = model.bootDraftsLoaded
                let preserveOtherGroups = Set(owners.keys).subtracting([group])
                CacheWrites.enqueue {
                    // Atomically publish the post-restore state for `(group, nextAccount)` under a strictly
                    // higher revision: write the complete merged snapshot to `target` FIRST (including explicit
                    // empty maps when the user cleared all fields during the pending window), then rewrite the
                    // three generic files with that revision (preserving all other groups' existing disk records),
                    // and remove `target` only after all three succeed.
                    let diskD = AppModel.savedDraftRecords(in: folder)
                    let diskC = AppModel.savedContextRecords(in: folder)
                    let diskM = AppModel.savedCommentRecords(in: folder)
                    let existingStash = Self.loadSavedInputs(group: group, account: nextAccount, in: folder)
                    let nextRev = Self.nextRevision(
                        group: group, account: nextAccount,
                        existingStash: existingStash,
                        diskDrafts: diskD, diskContexts: diskC, diskComments: diskM
                    )
                    let mergedSnapshot = SavedInputs(
                        drafts: persistedDrafts, contexts: persistedContexts, comments: persistedComments, revision: nextRev
                    )
                    let stagedOK = StateCache.saveNow(target, mergedSnapshot, in: folder)
                    guard stagedOK else {
                        // Do not write partial new-revision generic records if the single-file staging snapshot failed.
                        return
                    }
                    Self.stripGroupFromLegacy(group, account: nextAccount, in: folder)

                    guard bootLoadedNow else {
                        // While boot drafts are still loading for other groups, keep the authoritative merged
                        // snapshot in `target` (never delete the sole durable copy).
                        return
                    }

                    let preserveForeign = !owners.isEmpty
                    let wrote = AppModel.saveDraftsNow(
                            persistedDrafts, owners: owners, revisions: [group: nextRev],
                            preserveForeignOwners: preserveForeign, preserveGroups: preserveOtherGroups,
                            existingRecords: diskD, in: folder
                        )
                        && AppModel.saveContextsNow(
                            persistedContexts, owners: owners, revisions: [group: nextRev],
                            preserveForeignOwners: preserveForeign, preserveGroups: preserveOtherGroups,
                            existingRecords: diskC, in: folder
                        )
                        && AppModel.saveCommentsNow(
                            persistedComments, owners: owners, revisions: [group: nextRev],
                            preserveForeignOwners: preserveForeign, preserveGroups: preserveOtherGroups,
                            existingRecords: diskM, in: folder
                        )
                    guard wrote else { return }
                    StateCache.removeNow(target, in: folder)
                    Self.stripGroupFromLegacy(group, account: nextAccount, in: folder)
                }
            }
            replacements[group] = entry
        }
    }

    func setEnabled(_ value: Bool) {
        starterWriter.flush()
        guard enabled != value else { return }
        defaults.set(value, forKey: Self.setting)
        hasRun = true
        enabled = value
        agents.bind(nil)
        scope = nil
        bar = nil
        restoring = nil
        awaitingRow = nil
        choice = .main
    }

    /// Reopen the regular layout's place before turning off the trial, while neither setter writes it back.
    func leave(in model: AppModel) {
        guard enabled else { return }
        model.leavePhoneAgentRequest()
        model.sessionLists.leavePhoneDirectory()
        model.agentListFilters.leavePhone()
        applying = true
        defer { applying = false; setEnabled(false) }
        let original = Choice(saved: defaults.string(forKey: "assistant.current"), group: model.hub?.group ?? "")
        switch original {
        case .starter: model.assistantCurrent = nil
        case .conversation(let key) where !model.isDeletedConversation(key) && model.latest(key).map({ accepts($0, in: model) }) != false:
            model.assistantCurrent = key
        default: model.assistantCurrent = model.assistantMain
        }
        let tab = defaults.string(forKey: "app.tab").flatMap(AppTab.init(rawValue:)) ?? .assistant
        model.selectedTab = tab == .chats || tab == .messages ? tab : .assistant
    }

    /// Bind before applying a navigation intent. A replacement pairing may keep the same group and
    /// receive a notification before the first snapshot for the new account arrives.
    private func bind(_ next: Scope) {
        agents.bind(next)
        scope = next
        bar = defaults.stringArray(forKey: "phoneChats.bar." + next.suffix)
        choice = Choice(saved: defaults.string(forKey: next.choiceKey), group: next.group)
        restoring = nil
        awaitingRow = nil
    }

    func resume(_ scope: Scope?, in model: AppModel) {
        guard enabled, let scope, scope != self.scope else { return }
        bind(scope)
        applying = true
        defer { applying = false }
        switch choice {
        case .main: model.assistantCurrent = model.assistantMain
        case .starter: model.assistantCurrent = nil
        case .conversation(let key):
            restoring = key
            if model.isDeletedConversation(key) || model.latest(key).map({ !accepts($0, in: model) }) == true {
                returnToMain(model.assistantMain, in: model)
            } else {
                // A paged, filtered or offline list is not proof that a chat has gone away.
                model.assistantCurrent = key
            }
        }
    }

    private func accepts(_ row: Session, in model: AppModel) -> Bool {
        row.assistant && row.archived != true && row.deleted != true && !row.unlisted && !row.inSpace && model.assistantShows(row.manager)
    }

    /// A new intent supersedes restoration, including a notification targeting the same key. Never save a different
    /// assistant's transient deep link under the assistant that happened to be selected.
    func selected(_ key: SessionKey?, in model: AppModel) {
        guard enabled, !applying, let scope = model.phoneChatScope else { return }
        if scope != self.scope { bind(scope) }
        restoring = nil
        awaitingRow = nil
        guard let key else { record(.starter, scope: scope); return }
        guard key.group == scope.group, model.otherAssistant(of: key) == nil else { return }
        if key == model.assistantMain {
            record(.main, scope: scope)
        } else if let row = model.latest(key) {
            if accepts(row, in: model) { record(.conversation(key), scope: scope) }
        } else {
            // A direct open can precede the local list. Wait for its owner before persisting it, never
            // treating an explicit open as a restoration eligible for automatic fallback.
            awaitingRow = key
        }
    }

    func reconcile(in model: AppModel) {
        guard enabled, let key = restoring ?? awaitingRow, model.assistantCurrent == key, let row = model.latest(key) else { return }
        if awaitingRow == key { selected(key, in: model) }
        else if !accepts(row, in: model) { fallBack(from: key, in: model) }
    }

    func fallBack(from key: SessionKey, in model: AppModel) {
        guard enabled, restoring == key, model.assistantCurrent == key else { return }
        returnToMain(model.assistantMain, in: model)
    }

    func returnToMain(_ main: SessionKey?, in model: AppModel) {
        guard let scope, scope == model.phoneChatScope else { return }
        restoring = nil
        awaitingRow = nil
        record(.main, scope: scope)
        applying = true
        defer { applying = false }
        model.assistantCurrent = main
    }

    private func record(_ next: Choice, scope: Scope) {
        guard choice != next else { return }
        choice = next
        if let value = next.saved { defaults.set(value, forKey: scope.choiceKey) }
        else { defaults.removeObject(forKey: scope.choiceKey) }
    }
}

extension PairedHub {
    // Retain the account through a pairing-to-device credential trade, not a replacement pairing.
    nonisolated var phoneAccountID: String {
        id + "-" + (tradedPairing ?? DeviceCredentialTrade.fingerprint(config.token))
    }
}

extension AppModel {
    func phoneAccount(in group: String) -> String? {
        if link(group)?.isDemo == true { return NavigationCounts.demo }
        return registry.primary(group)?.phoneAccountID
    }

    func phoneChatScope(for group: String) -> PhoneChatResume.Scope? {
        guard let account = phoneAccount(in: group) else { return nil }
        return .init(group: group, account: account,
                     assistant: assistantPick(in: group) ?? managerRosters[group]?.defaultID ?? ManagerRoster.assistant)
    }

    var phoneChatScope: PhoneChatResume.Scope? {
        guard let hub else { return nil }
        return phoneChatScope(for: hub.group)
    }

    /// Current-group Agents keep `phoneChats.scope.suffix` for checkpoint compatibility;
    /// cross-group Agents bind to their target group's account so a pairing change invalidates them.
    func phoneReadingOwner(for key: SessionKey) -> String? {
        guard usesPhoneChats else { return nil }
        if let scope = phoneChats.scope, key.group == scope.group,
           phoneAccount(in: key.group) == scope.account {
            return scope.suffix
        }
        return phoneChatScope(for: key.group)?.suffix
    }

    func setPhoneChats(_ on: Bool) {
        guard on != phoneChats.enabled, UIDevice.current.userInterfaceIdiom == .phone else { return }
        if on {
            phoneChats.setEnabled(true)
            phoneChats.tagLegacyInputsOnEnable(in: self)
            phoneChats.resume(phoneChatScope, in: self)
            selectedTab = .assistant
        } else {
            phoneChats.leave(in: self)
        }
    }
}
#endif
