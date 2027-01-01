import Foundation
import PersonaWire

/// Plain-language names and causal explanations for the canonical 3+1 permission model (RFC #51621).
/// One vocabulary for Permissions, Automation and Agent settings, in en, zh-Hans and ja through the
/// shared Apple string catalog. Wire tokens are never shown to owners.
nonisolated enum PermissionPolicyCopy {
    // MARK: Blocks

    static var permissionsTitle: String { String(localized: "Permissions [Agent Permissions]") }
    static var presetsTitle: String { String(localized: "Presets [Agent Permissions]") }
    static var presetsDetail: String {
        String(localized: "Pick a starting point. Nothing changes on the server until you save. [Agent Permissions]")
    }
    static var workspaceBlockTitle: String { String(localized: "Workspace & Device [Agent Permissions]") }
    static var workspaceBlockDetail: String {
        String(localized: "What Agents and Assistant may change on your computers: files, commands, and high-risk operations. [Agent Permissions]")
    }
    static var personalBlockTitle: String { String(localized: "Outward & Personal Domains [Agent Permissions]") }
    static var personalBlockDetail: String {
        String(localized: "Actions outside your computers: spending, health and privacy spaces, and speaking as you. Separate from workspace access. [Agent Permissions]")
    }
    static var credentialBlockTitle: String { String(localized: "Credentials & Sovereignty [Agent Permissions]") }
    static var credentialBlockDetail: String {
        String(localized: "How Persona handles passwords, verification codes, locks, and changes to these permission settings. [Agent Permissions]")
    }
    static var triggerBlockTitle: String { String(localized: "Trigger Trust & Automation [Agent Permissions]") }
    static var triggerBlockDetail: String {
        String(localized: "What scheduled tasks, webhooks, and untrusted external inputs may do before you approve. [Agent Permissions]")
    }

    // MARK: Presets

    static func presetTitle(_ preset: PermissionPreset) -> String {
        switch preset {
        case .strictControl: String(localized: "Strict control [Agent Permissions]")
        case .developerVelocity: String(localized: "Developer velocity [Agent Permissions]")
        case .fullCustody: String(localized: "Full custody [Agent Permissions]")
        default: String(localized: "Custom [Agent Permissions]")
        }
    }

    static func presetDetail(_ preset: PermissionPreset) -> String {
        switch preset {
        case .strictControl:
            String(localized: "Asks before every workspace change and every personal action. Automations only draft; untrusted input is ignored. [Agent Permissions]")
        case .developerVelocity:
            String(localized: "Agents edit files and run commands without asking, while high-risk changes still confirm. Personal domains ask, credentials stay isolated, and automation follows allowlists. [Agent Permissions]")
        case .fullCustody:
            String(localized: "Maximum delegation: Full access with high-risk confirmations off, and full delegation for personal domains, credentials, automation, and external triggers. Hard boundaries still apply. [Agent Permissions]")
        default:
            String(localized: "A custom policy that matches none of the three presets. [Agent Permissions]")
        }
    }

    static var recommendedBadge: String { String(localized: "Recommended [Agent Permissions]") }
    static var customPresetTitle: String { String(localized: "Custom [Agent Permissions]") }

    // MARK: Workspace & Device

    static var workspaceAccessTitle: String { String(localized: "Workspace access [Agent Permissions]") }
    static var confirmHighRiskTitle: String { String(localized: "Confirm before high-risk changes [Agent Permissions]") }
    static var confirmHighRiskDetail: String {
        String(localized: "Force-push, merging to protected branches, production deploys, and irreversible deletes ask for your confirmation first. [Agent Permissions]")
    }
    static var confirmHighRiskFullAccessDetail: String {
        String(localized: "Only applies under Full access. Turn it off to let Agents run these changes without asking. [Agent Permissions]")
    }

    static func workspaceTierTitle(_ tier: PermissionWorkspaceTier) -> String {
        switch tier {
        case .askEveryTime: String(localized: "Ask every time [Agent Permissions]")
        case .autoEdit: String(localized: "Auto-edit [Agent Permissions]")
        case .fullAccess: String(localized: "Full access [Agent Permissions]")
        default: unknownTierTitle
        }
    }

    static func workspaceTierDetail(_ tier: PermissionWorkspaceTier) -> String {
        switch tier {
        case .askEveryTime:
            String(localized: "Agents ask before editing files or running commands. Assistant confirms each sensitive step. [Agent Permissions]")
        case .autoEdit:
            String(localized: "Agents may edit files without asking and still ask before running commands. Engines without Auto-edit fall back to asking every time. [Agent Permissions]")
        case .fullAccess:
            String(localized: "Agents edit files and run commands without asking, and Assistant handles most steps automatically. [Agent Permissions]")
        default:
            ""
        }
    }

    // MARK: Outward & Personal Domains

    static func personalDomainTitle(_ domain: PermissionPersonalDomain) -> String {
        switch domain {
        case .moneySpending: String(localized: "Money & spending [Agent Permissions]")
        case .healthPrivacy: String(localized: "Health & privacy spaces [Agent Permissions]")
        case .speakingAsOwner: String(localized: "Speaking as the owner [Agent Permissions]")
        }
    }

    static func personalDomainDetail(_ domain: PermissionPersonalDomain) -> String {
        switch domain {
        case .moneySpending:
            String(localized: "Payments, purchases, and transfers. [Agent Permissions]")
        case .healthPrivacy:
            String(localized: "Health data, private spaces, and personal records. [Agent Permissions]")
        case .speakingAsOwner:
            String(localized: "Sending messages and outward actions as you. [Agent Permissions]")
        }
    }

    static func personalTierTitle(_ tier: PermissionPersonalTier) -> String {
        switch tier {
        case .disabled: String(localized: "Disabled [Agent Permissions]")
        case .askEveryTime: String(localized: "Ask every time [Agent Permissions]")
        case .autoWithinScope: String(localized: "Auto within scope [Agent Permissions]")
        case .fullDelegation: String(localized: "Full delegation [Agent Permissions]")
        default: unknownTierTitle
        }
    }

    static func personalTierDetail(_ tier: PermissionPersonalTier) -> String {
        switch tier {
        case .disabled:
            String(localized: "Persona never acts in this domain. [Agent Permissions]")
        case .askEveryTime:
            String(localized: "Every action here asks for your confirmation first. [Agent Permissions]")
        case .autoWithinScope:
            String(localized: "Actions inside the saved limits and allowlists run without asking; anything beyond them asks first. [Agent Permissions]")
        case .fullDelegation:
            String(localized: "Persona can act in this domain without asking. [Agent Permissions]")
        default:
            ""
        }
    }

    // MARK: Credentials & Sovereignty

    static func credentialDomainTitle(_ domain: PermissionCredentialDomain) -> String {
        switch domain {
        case .passwordsLogin: String(localized: "Passwords & login [Agent Permissions]")
        case .secondFactor: String(localized: "Two-step verification [Agent Permissions]")
        case .devicePhysicalLock: String(localized: "Device & physical locks [Agent Permissions]")
        case .policySettingsMutation: String(localized: "Editing permission settings [Agent Permissions]")
        }
    }

    static func credentialDomainDetail(_ domain: PermissionCredentialDomain) -> String {
        switch domain {
        case .passwordsLogin:
            String(localized: "Saved passwords and sign-in forms. [Agent Permissions]")
        case .secondFactor:
            String(localized: "One-time codes and two-step verification prompts. [Agent Permissions]")
        case .devicePhysicalLock:
            String(localized: "Screen locks, smart locks, and security systems. [Agent Permissions]")
        case .policySettingsMutation:
            String(localized: "Changing these permission choices and security settings. [Agent Permissions]")
        }
    }

    static func credentialTierTitle(_ tier: PermissionCredentialTier) -> String {
        switch tier {
        case .disabled: String(localized: "Disabled [Agent Permissions]")
        case .ownerIsolatedOnly: String(localized: "Owner-isolated only [Agent Permissions]")
        case .managedVaultAutoFill: String(localized: "Managed vault auto-fill [Agent Permissions]")
        case .fullDelegation: String(localized: "Full delegation [Agent Permissions]")
        default: unknownTierTitle
        }
    }

    static func credentialTierDetail(_ tier: PermissionCredentialTier) -> String {
        switch tier {
        case .disabled:
            String(localized: "Persona never uses or fills this kind of credential. [Agent Permissions]")
        case .ownerIsolatedOnly:
            String(localized: "Only you can use it in an isolated flow; Persona never reads or fills it. [Agent Permissions]")
        case .managedVaultAutoFill:
            String(localized: "Persona fills allowlisted sites from the managed vault; anything else asks first. [Agent Permissions]")
        case .fullDelegation:
            String(localized: "Persona may use this credential without asking. [Agent Permissions]")
        default:
            ""
        }
    }

    // MARK: Trigger Trust & Automation

    static var automationRulesTitle: String { String(localized: "Automation rules [Agent Permissions]") }
    static var automationRulesDetail: String {
        String(localized: "What scheduled tasks, webhooks, and other automations may do. [Agent Permissions]")
    }
    static var externalInputTitle: String { String(localized: "Untrusted external input [Agent Permissions]") }
    static var externalInputDetail: String {
        String(localized: "What unknown senders, external mail, and web pages may do. [Agent Permissions]")
    }

    static func automationTierTitle(_ tier: PermissionAutomationTier) -> String {
        switch tier {
        case .draft: String(localized: "Draft only [Agent Permissions]")
        case .ruleAllowlist: String(localized: "Rule allowlist [Agent Permissions]")
        case .fullDelegation: String(localized: "Full delegation [Agent Permissions]")
        default: unknownTierTitle
        }
    }

    static func automationTierDetail(_ tier: PermissionAutomationTier) -> String {
        switch tier {
        case .draft:
            String(localized: "Scheduled tasks, webhooks, and other automations can prepare drafts, but cannot act until you approve. [Agent Permissions]")
        case .ruleAllowlist:
            String(localized: "Automations may run only the actions and targets listed in their rules; anything else is denied or asks first. [Agent Permissions]")
        case .fullDelegation:
            String(localized: "Automations can act without asking, within the other permission blocks. [Agent Permissions]")
        default:
            ""
        }
    }

    static func externalTierTitle(_ tier: PermissionExternalTier) -> String {
        switch tier {
        case .ignore: String(localized: "Ignore & log [Agent Permissions]")
        case .readOnlyDraft: String(localized: "Read-only & draft [Agent Permissions]")
        case .allowlisted: String(localized: "Allowlisted [Agent Permissions]")
        case .fullDelegation: String(localized: "Full delegation [Agent Permissions]")
        default: unknownTierTitle
        }
    }

    static func externalTierDetail(_ tier: PermissionExternalTier) -> String {
        switch tier {
        case .ignore:
            String(localized: "Messages from unknown senders, external mail, and web pages are ignored and logged; Persona takes no action. [Agent Permissions]")
        case .readOnlyDraft:
            String(localized: "Persona may read untrusted content and prepare drafts, but cannot act on it without your approval. [Agent Permissions]")
        case .allowlisted:
            String(localized: "Only the actions and senders on the allowlist may run; everything else is denied or asks first. [Agent Permissions]")
        case .fullDelegation:
            String(localized: "Untrusted inputs can drive actions without asking, within the other permission blocks. [Agent Permissions]")
        default:
            ""
        }
    }

    static var unknownTierTitle: String { String(localized: "Custom (newer server) [Agent Permissions]") }

    // MARK: Limits and allowlists

    /// Scope limits that actually constrain this domain, matching the server evaluator:
    /// money spending uses amount caps, merchants and recipients; health/privacy and speaking as the
    /// owner use channels and recipients. Other dimensions are ignored by the evaluator and never shown.
    static func personalScopeSummary(_ scope: PermissionScopeLimits, domain: PermissionPersonalDomain) -> String {
        var parts: [String] = []
        switch domain {
        case .moneySpending:
            if let cents = scope.perTransactionCapCents, cents > 0 {
                parts.append(labeled(String(localized: "Per-transaction cap [Agent Permissions]"), amount(cents)))
            }
            if let cents = scope.dailyCapCents, cents > 0 {
                parts.append(labeled(String(localized: "Daily cap [Agent Permissions]"), amount(cents)))
            }
            if let list = scope.allowedMerchants, !list.isEmpty {
                parts.append(labeled(String(localized: "Allowed merchants [Agent Permissions]"), list.joined(separator: ", ")))
            }
            if let list = scope.allowedRecipients, !list.isEmpty {
                parts.append(labeled(String(localized: "Allowed recipients [Agent Permissions]"), list.joined(separator: ", ")))
            }
        case .healthPrivacy, .speakingAsOwner:
            if let list = scope.allowedChannels, !list.isEmpty {
                parts.append(labeled(String(localized: "Allowed channels [Agent Permissions]"), list.joined(separator: ", ")))
            }
            if let list = scope.allowedRecipients, !list.isEmpty {
                parts.append(labeled(String(localized: "Allowed recipients [Agent Permissions]"), list.joined(separator: ", ")))
            }
        }
        return parts.isEmpty
            ? String(localized: "No limits set — every action asks first. [Agent Permissions]")
            : parts.joined(separator: " · ")
    }

    static func vaultTargetsSummary(_ targets: [String]?) -> String {
        guard let targets, !targets.isEmpty else {
            return String(localized: "No vault sites allowlisted — every site asks first. [Agent Permissions]")
        }
        return labeled(String(localized: "Allowed vault sites [Agent Permissions]"), targets.joined(separator: ", "))
    }

    static func automationRulesSummary(_ rules: [PermissionAutomationRule]?) -> String {
        let count = rules?.count ?? 0
        guard count > 0 else {
            return String(localized: "No automation rules yet — automations that do not match a rule are denied. [Agent Permissions]")
        }
        return labeled(String(localized: "Automation rules configured [Agent Permissions]"), String(count))
    }

    static func externalAllowedActionsSummary(_ actions: [String]?) -> String {
        guard let actions, !actions.isEmpty else {
            return String(localized: "No allowed actions listed — untrusted input stays read-only. [Agent Permissions]")
        }
        return labeled(String(localized: "Allowed external actions [Agent Permissions]"), actions.joined(separator: ", "))
    }

    private static func labeled(_ title: String, _ value: String) -> String { "\(title): \(value)" }

    private static func amount(_ cents: Int64) -> String {
        String(format: "%.2f", locale: Locale.current, Double(cents) / 100)
    }

    // MARK: Hard boundaries and scopes

    static var hardBoundariesTitle: String { String(localized: "Hard boundaries [Agent Permissions]") }
    static var hardBoundariesDetail: String { String(localized: "These stay protected at every level: [Agent Permissions]") }
    static var hardBoundaries: [String] {
        [
            String(localized: "Read-only tasks can never be promoted to write access, even under Full access. [Agent Permissions]"),
            String(localized: "Irreversible plans always wait for you to start them. [Agent Permissions]"),
            String(localized: "Passwords, sign-in, and two-step verification are controlled by Credentials & Sovereignty, not by Workspace & Device. Workspace Full access never unlocks them. [Agent Permissions]"),
            String(localized: "Device and physical locks are controlled by Credentials & Sovereignty. Workspace Full access never unlocks them. [Agent Permissions]"),
            String(localized: "Outward actions from health and privacy spaces are controlled by Outward & Personal Domains. Workspace Full access never lets private-space content be sent out. [Agent Permissions]"),
            String(localized: "Untrusted external input and automations can never change these permission settings. [Agent Permissions]"),
        ]
    }

    static var scopesTitle: String { String(localized: "What each scope covers [Agent Permissions]") }
    static var scopes: [PermissionScopeNote] {
        [
            PermissionScopeNote(id: "global",
                title: String(localized: "Global level [Agent Permissions]"),
                detail: String(localized: "The default for new work across Agents and Assistant on your computers. [Agent Permissions]")),
            PermissionScopeNote(id: "session",
                title: String(localized: "Session permission [Agent Permissions]"),
                detail: String(localized: "Chosen for one conversation when it starts or from its menu. It applies only to that conversation and never changes this page. [Agent Permissions]")),
            PermissionScopeNote(id: "launcher",
                title: String(localized: "Launcher and role exceptions [Agent Permissions]"),
                detail: String(localized: "A launcher (such as Cursor) or a dispatch role can carry its own default for sessions or tasks it starts. It applies only there; everything else follows the global level. [Agent Permissions]")),
            PermissionScopeNote(id: "legacy",
                title: String(localized: "Legacy Persona default permission [Agent Permissions]"),
                detail: String(localized: "Older hubs stored the default for Persona chats, the supervisor, and scheduled tasks in a separate field. The server derives the policy above from it; saving here replaces the split legacy settings. [Agent Permissions]")),
        ]
    }

    // MARK: Saved and unsaved state

    static var savedOnServer: String { String(localized: "Saved on server [Agent Permissions]") }
    static var unsavedChanges: String { String(localized: "Unsaved changes [Agent Permissions]") }
    static var needsConfirmation: String { String(localized: "Needs confirmation [Agent Permissions]") }
    static var unsavedBanner: String {
        String(localized: "You have unsaved changes. They are not active until you save them to the server. [Agent Permissions]")
    }
    static var saveChanges: String { String(localized: "Save changes [Agent Permissions]") }
    static var discardChanges: String { String(localized: "Discard changes [Agent Permissions]") }
    static var permissionsSaved: String { String(localized: "Permissions saved [Agent Permissions]") }
    static var escalationTitle: String { String(localized: "Allow wider access? [Agent Permissions]") }
    static var escalationMessage: String {
        String(localized: "This change gives Persona or Agents more authority than your saved settings. Confirm to save it. [Agent Permissions]")
    }
    static var escalationConfirm: String { String(localized: "Allow and Save [Agent Permissions]") }

    // MARK: Migration notices (plain language; raw server reasons are never rendered)

    enum MigrationNotice: Equatable, Sendable {
        case none, legacyMixed, reconciliationRequired, invalidStoredPolicy
    }

    static func migrationNotice(_ migration: PermissionMigrationView?) -> MigrationNotice {
        guard let migration else { return .none }
        if migration.source == .invalidStoredPolicy { return .invalidStoredPolicy }
        if migration.legacyMixed || migration.source == .legacyMixed { return .legacyMixed }
        if migration.reconciliationRequired { return .reconciliationRequired }
        // A clean legacy projection is still not an explicitly stored policy: ask the owner to review
        // and save once so the migration completes without needing an unrelated edit.
        if migration.source == .legacyMigration { return .reconciliationRequired }
        return .none
    }

    static func migrationTitle(_ notice: MigrationNotice) -> String {
        switch notice {
        case .none: ""
        case .legacyMixed: String(localized: "Older permission settings disagreed [Agent Permissions]")
        case .reconciliationRequired: String(localized: "Review your permission settings [Agent Permissions]")
        case .invalidStoredPolicy: String(localized: "Saved permission settings couldn't be read [Agent Permissions]")
        }
    }

    static func migrationMessage(_ notice: MigrationNotice) -> String {
        switch notice {
        case .none: ""
        case .legacyMixed:
            String(localized: "Your saved settings from an earlier version gave conflicting answers. Persona kept the stricter reading and did not widen access. Review the choices below and save to confirm. [Agent Permissions]")
        case .reconciliationRequired:
            String(localized: "Some saved settings from an earlier version need one confirmation. Nothing has been widened. Review the choices below and save to confirm. [Agent Permissions]")
        case .invalidStoredPolicy:
            String(localized: "Persona fell back to the safer settings from the previous version. Review the choices below and save to confirm. [Agent Permissions]")
        }
    }

    // MARK: Automation (read-only derived display)

    static var automationSummaryTitle: String { String(localized: "Automation summary [Agent Permissions]") }
    static var automationSummaryDetail: String {
        String(localized: "Derived from your Permissions. This page is read-only. [Agent Permissions]")
    }
    static var openPermissions: String { String(localized: "Open Permissions [Agent Permissions]") }
    static var policyPresetTitle: String { String(localized: "Policy preset [Agent Permissions]") }
    static var legacyOrchestrationTitle: String { String(localized: "Legacy task orchestration [Agent Permissions]") }
    static var legacyGuided: String { String(localized: "Guided [Agent Permissions]") }
    static var legacyFullAutonomy: String { String(localized: "Full Autonomy [Agent Permissions]") }
    static var automationManagedInPermissions: String {
        String(localized: "Managed in Permissions [Agent Permissions]")
    }

    static func legacyOrchestrationLabel(_ raw: String) -> String {
        switch raw {
        case "autonomous": legacyFullAutonomy
        case "guided", "model_led": legacyGuided
        default: customPresetTitle
        }
    }
}

/// One plain-language scope note shown on the Permissions home.
nonisolated struct PermissionScopeNote: Identifiable, Equatable, Sendable {
    let id: String
    let title: String
    let detail: String
}

/// One Track 2 sub-domain, with its position in the canonical policy.
nonisolated enum PermissionPersonalDomain: String, CaseIterable, Identifiable, Sendable {
    case moneySpending = "money_spending"
    case healthPrivacy = "health_privacy"
    case speakingAsOwner = "speaking_as_owner"

    var id: String { rawValue }

    func policy(_ policy: PermissionPolicy) -> PermissionPersonalDomainPolicy {
        switch self {
        case .moneySpending: policy.personal.moneySpending
        case .healthPrivacy: policy.personal.healthPrivacy
        case .speakingAsOwner: policy.personal.speakingAsOwner
        }
    }

    func setTier(_ tier: PermissionPersonalTier, in policy: inout PermissionPolicy) {
        switch self {
        case .moneySpending: policy.personal.moneySpending.tier = tier
        case .healthPrivacy: policy.personal.healthPrivacy.tier = tier
        case .speakingAsOwner: policy.personal.speakingAsOwner.tier = tier
        }
    }
}

/// One Track 3 sub-domain, with its position in the canonical policy.
nonisolated enum PermissionCredentialDomain: String, CaseIterable, Identifiable, Sendable {
    case passwordsLogin = "passwords_login"
    case secondFactor = "second_factor"
    case devicePhysicalLock = "device_physical_lock"
    case policySettingsMutation = "policy_settings_mutation"

    var id: String { rawValue }

    func policy(_ policy: PermissionPolicy) -> PermissionCredentialDomainPolicy {
        switch self {
        case .passwordsLogin: policy.credentials.passwordsLogin
        case .secondFactor: policy.credentials.secondFactor
        case .devicePhysicalLock: policy.credentials.devicePhysicalLock
        case .policySettingsMutation: policy.credentials.policySettingsMutation
        }
    }

    func setTier(_ tier: PermissionCredentialTier, in policy: inout PermissionPolicy) {
        switch self {
        case .passwordsLogin: policy.credentials.passwordsLogin.tier = tier
        case .secondFactor: policy.credentials.secondFactor.tier = tier
        case .devicePhysicalLock: policy.credentials.devicePhysicalLock.tier = tier
        case .policySettingsMutation: policy.credentials.policySettingsMutation.tier = tier
        }
    }
}

/// Read-only Automation view state derived directly from the server's 3+1 projection and migration
/// state. Automation never writes a policy of its own; it displays what Permissions already decided
/// and links to the Permissions home. Older hubs without a 3+1 projection fall back to their
/// server-reported legacy orchestration value.
nonisolated struct PermissionAutomationSummary: Equatable, Sendable {
    enum Source: Equatable, Sendable {
        case policy(preset: PermissionPreset)
        case legacyOrchestration(String)
        case unavailable
    }

    let source: Source
    let automationTier: PermissionAutomationTier?
    let externalTier: PermissionExternalTier?
    let automationRules: [PermissionAutomationRule]?
    let externalAllowedActions: [String]?
    let migrationNotice: PermissionPolicyCopy.MigrationNotice
    /// Automation is a read-only projection: it offers no write control of its own.
    let isReadOnly = true

    init(projection: PermissionPolicyProjection?, migration: PermissionMigrationView?,
         legacyOrchestrationPolicy: String?) {
        if let projection {
            source = .policy(preset: projection.preset)
            automationTier = projection.policy.trigger.automationTier
            externalTier = projection.policy.trigger.externalTier
            automationRules = projection.policy.trigger.automationRules
            externalAllowedActions = projection.policy.trigger.externalAllowedActions
        } else if let legacy = legacyOrchestrationPolicy?.trimmingCharacters(in: .whitespacesAndNewlines), !legacy.isEmpty {
            source = .legacyOrchestration(legacy)
            automationTier = nil
            externalTier = nil
            automationRules = nil
            externalAllowedActions = nil
        } else {
            source = .unavailable
            automationTier = nil
            externalTier = nil
            automationRules = nil
            externalAllowedActions = nil
        }
        migrationNotice = PermissionPolicyCopy.migrationNotice(migration)
    }

    var hasPolicy: Bool {
        if case .policy = source { return true }
        return false
    }

    var presetTitle: String? {
        if case .policy(let preset) = source { return PermissionPolicyCopy.presetTitle(preset) }
        return nil
    }

    var automationTierTitle: String? { automationTier.map(PermissionPolicyCopy.automationTierTitle) }
    var automationTierDetail: String? { automationTier.map(PermissionPolicyCopy.automationTierDetail) }
    var externalTierTitle: String? { externalTier.map(PermissionPolicyCopy.externalTierTitle) }
    var externalTierDetail: String? { externalTier.map(PermissionPolicyCopy.externalTierDetail) }
    var automationRulesSummary: String? {
        automationTier == .ruleAllowlist ? PermissionPolicyCopy.automationRulesSummary(automationRules) : nil
    }
    var externalAllowedActionsSummary: String? {
        externalTier == .allowlisted ? PermissionPolicyCopy.externalAllowedActionsSummary(externalAllowedActions) : nil
    }
    var legacyOrchestrationLabel: String? {
        if case .legacyOrchestration(let raw) = source { return PermissionPolicyCopy.legacyOrchestrationLabel(raw) }
        return nil
    }
}
