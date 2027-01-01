import Foundation

// The canonical 3+1 permission policy wire contract (RFC #51621, Phase 1B server projection).
// Mirrors `server/internal/permissionmodel/modelwire/model.go` and
// `server/internal/assistantwire/permission_tier_state.go`:
//   - one trigger trust axis (automation rules and untrusted external input),
//   - three capability tracks (workspace & device, outward & personal domains, credentials & sovereignty),
//   - the three preset profiles and the server-derived `custom` projection,
//   - the migration view projected beside the policy on /assistant and /model-config.
// Raw string wrappers keep values a newer server may add intact, so decoding never fails closed on
// the whole assistant state and a full policy document round-trips unchanged.

/// One closed-set wire token: a known member or a value from a newer server kept verbatim.
public nonisolated protocol PermissionWireToken: RawRepresentable, Codable, Hashable, Sendable where RawValue == String {
    init(rawValue: String)
}

public extension PermissionWireToken {
    init(from decoder: Decoder) throws {
        self.init(rawValue: try decoder.singleValueContainer().decode(String.self))
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}

/// The preset profile a projected policy matches, or `custom` when it matches none.
public nonisolated struct PermissionPreset: PermissionWireToken {
    public var rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }

    public static let strictControl = PermissionPreset(rawValue: "strict_control")
    public static let developerVelocity = PermissionPreset(rawValue: "developer_velocity")
    public static let fullCustody = PermissionPreset(rawValue: "full_custody")
    /// Server projection only; never accepted as a preset write.
    public static let custom = PermissionPreset(rawValue: "custom")

    /// The three presets a write may choose, in canonical order.
    public static let selectable: [PermissionPreset] = [.strictControl, .developerVelocity, .fullCustody]
    public var isSelectable: Bool { Self.selectable.contains(self) }
}

/// Bounds what an owner-configured automation rule may do (Axis 1).
public nonisolated struct PermissionAutomationTier: PermissionWireToken {
    public var rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }

    public static let draft = PermissionAutomationTier(rawValue: "draft")
    public static let ruleAllowlist = PermissionAutomationTier(rawValue: "rule_allowlist")
    public static let fullDelegation = PermissionAutomationTier(rawValue: "full_delegation")

    public static let all: [PermissionAutomationTier] = [.draft, .ruleAllowlist, .fullDelegation]
}

/// Bounds what an untrusted external input may do (Axis 1).
public nonisolated struct PermissionExternalTier: PermissionWireToken {
    public var rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }

    public static let ignore = PermissionExternalTier(rawValue: "ignore")
    public static let readOnlyDraft = PermissionExternalTier(rawValue: "read_only_draft")
    public static let allowlisted = PermissionExternalTier(rawValue: "allowlisted")
    public static let fullDelegation = PermissionExternalTier(rawValue: "full_delegation")

    public static let all: [PermissionExternalTier] = [.ignore, .readOnlyDraft, .allowlisted, .fullDelegation]
}

/// Track 1's three-tier workspace and device authority.
public nonisolated struct PermissionWorkspaceTier: PermissionWireToken {
    public var rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }

    public static let askEveryTime = PermissionWorkspaceTier(rawValue: "ask_every_time")
    public static let autoEdit = PermissionWorkspaceTier(rawValue: "auto_edit")
    public static let fullAccess = PermissionWorkspaceTier(rawValue: "full_access")

    public static let all: [PermissionWorkspaceTier] = [.askEveryTime, .autoEdit, .fullAccess]
}

/// Track 2's uniform four-tier personal authority.
public nonisolated struct PermissionPersonalTier: PermissionWireToken {
    public var rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }

    public static let disabled = PermissionPersonalTier(rawValue: "disabled")
    public static let askEveryTime = PermissionPersonalTier(rawValue: "ask_every_time")
    public static let autoWithinScope = PermissionPersonalTier(rawValue: "auto_within_scope")
    public static let fullDelegation = PermissionPersonalTier(rawValue: "full_delegation")

    public static let all: [PermissionPersonalTier] = [.disabled, .askEveryTime, .autoWithinScope, .fullDelegation]
}

/// Track 3's uniform four-tier credential authority.
public nonisolated struct PermissionCredentialTier: PermissionWireToken {
    public var rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }

    public static let disabled = PermissionCredentialTier(rawValue: "disabled")
    public static let ownerIsolatedOnly = PermissionCredentialTier(rawValue: "owner_isolated_only")
    public static let managedVaultAutoFill = PermissionCredentialTier(rawValue: "managed_vault_auto_fill")
    public static let fullDelegation = PermissionCredentialTier(rawValue: "full_delegation")

    public static let all: [PermissionCredentialTier] = [.disabled, .ownerIsolatedOnly, .managedVaultAutoFill, .fullDelegation]
}

/// Where a projected 3+1 policy came from.
public nonisolated struct PermissionMigrationSource: PermissionWireToken {
    public var rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }

    public static let explicitPolicy = PermissionMigrationSource(rawValue: "explicit_policy")
    public static let legacyMigration = PermissionMigrationSource(rawValue: "legacy_migration")
    public static let legacyMixed = PermissionMigrationSource(rawValue: "legacy_mixed")
    public static let invalidStoredPolicy = PermissionMigrationSource(rawValue: "invalid_stored_policy")
}

/// One explicit automation allowlist: a declared source, the actions it may run, and the targets it may reach.
public nonisolated struct PermissionAutomationRule: Codable, Hashable, Sendable {
    public var id: String
    public var source: String
    public var allowedActions: [String]?
    public var targetAllowlist: [String]?

    public init(id: String, source: String, allowedActions: [String]? = nil, targetAllowlist: [String]? = nil) {
        self.id = id
        self.source = source
        self.allowedActions = allowedActions
        self.targetAllowlist = targetAllowlist
    }

    enum CodingKeys: String, CodingKey {
        case id, source
        case allowedActions = "allowed_actions"
        case targetAllowlist = "target_allowlist"
    }
}

/// Axis 1's configuration.
public nonisolated struct PermissionTriggerPolicy: Codable, Hashable, Sendable {
    public var automationTier: PermissionAutomationTier
    public var externalTier: PermissionExternalTier
    public var automationRules: [PermissionAutomationRule]?
    public var externalAllowedActions: [String]?

    public init(automationTier: PermissionAutomationTier, externalTier: PermissionExternalTier,
                automationRules: [PermissionAutomationRule]? = nil, externalAllowedActions: [String]? = nil) {
        self.automationTier = automationTier
        self.externalTier = externalTier
        self.automationRules = automationRules
        self.externalAllowedActions = externalAllowedActions
    }

    enum CodingKeys: String, CodingKey {
        case automationTier = "automation_tier"
        case externalTier = "external_tier"
        case automationRules = "automation_rules"
        case externalAllowedActions = "external_allowed_actions"
    }
}

/// Track 1's configuration. `confirmHighRiskChanges` is on in the default, Strict control and Developer velocity
/// presets, and may be off only under Full access.
public nonisolated struct PermissionWorkspacePolicy: Codable, Hashable, Sendable {
    public var tier: PermissionWorkspaceTier
    public var confirmHighRiskChanges: Bool

    public init(tier: PermissionWorkspaceTier, confirmHighRiskChanges: Bool) {
        self.tier = tier
        self.confirmHighRiskChanges = confirmHighRiskChanges
    }

    enum CodingKeys: String, CodingKey {
        case tier
        case confirmHighRiskChanges = "confirm_high_risk_changes"
    }
}

/// Bounds one auto-within-scope personal domain. Amounts are in minor currency units.
public nonisolated struct PermissionScopeLimits: Codable, Hashable, Sendable {
    public var perTransactionCapCents: Int64?
    public var dailyCapCents: Int64?
    public var allowedMerchants: [String]?
    public var allowedChannels: [String]?
    public var allowedRecipients: [String]?

    public init(perTransactionCapCents: Int64? = nil, dailyCapCents: Int64? = nil,
                allowedMerchants: [String]? = nil, allowedChannels: [String]? = nil,
                allowedRecipients: [String]? = nil) {
        self.perTransactionCapCents = perTransactionCapCents
        self.dailyCapCents = dailyCapCents
        self.allowedMerchants = allowedMerchants
        self.allowedChannels = allowedChannels
        self.allowedRecipients = allowedRecipients
    }

    enum CodingKeys: String, CodingKey {
        case perTransactionCapCents = "per_transaction_cap_cents"
        case dailyCapCents = "daily_cap_cents"
        case allowedMerchants = "allowed_merchants"
        case allowedChannels = "allowed_channels"
        case allowedRecipients = "allowed_recipients"
    }

    public var isEmpty: Bool {
        perTransactionCapCents == nil && dailyCapCents == nil && allowedMerchants == nil &&
            allowedChannels == nil && allowedRecipients == nil
    }
}

/// One Track 2 sub-domain's tier and scope.
public nonisolated struct PermissionPersonalDomainPolicy: Codable, Hashable, Sendable {
    public var tier: PermissionPersonalTier
    public var scope: PermissionScopeLimits

    public init(tier: PermissionPersonalTier, scope: PermissionScopeLimits = PermissionScopeLimits()) {
        self.tier = tier
        self.scope = scope
    }
}

/// The three independent Track 2 sub-domains.
public nonisolated struct PermissionPersonalPolicies: Codable, Hashable, Sendable {
    public var moneySpending: PermissionPersonalDomainPolicy
    public var healthPrivacy: PermissionPersonalDomainPolicy
    public var speakingAsOwner: PermissionPersonalDomainPolicy

    public init(moneySpending: PermissionPersonalDomainPolicy, healthPrivacy: PermissionPersonalDomainPolicy,
                speakingAsOwner: PermissionPersonalDomainPolicy) {
        self.moneySpending = moneySpending
        self.healthPrivacy = healthPrivacy
        self.speakingAsOwner = speakingAsOwner
    }

    enum CodingKeys: String, CodingKey {
        case moneySpending = "money_spending"
        case healthPrivacy = "health_privacy"
        case speakingAsOwner = "speaking_as_owner"
    }
}

/// One Track 3 sub-domain's tier and allowed vault targets.
public nonisolated struct PermissionCredentialDomainPolicy: Codable, Hashable, Sendable {
    public var tier: PermissionCredentialTier
    public var allowedVaultTargets: [String]?

    public init(tier: PermissionCredentialTier, allowedVaultTargets: [String]? = nil) {
        self.tier = tier
        self.allowedVaultTargets = allowedVaultTargets
    }

    enum CodingKeys: String, CodingKey {
        case tier
        case allowedVaultTargets = "allowed_vault_targets"
    }
}

/// The four independent Track 3 sub-domains.
public nonisolated struct PermissionCredentialPolicies: Codable, Hashable, Sendable {
    public var passwordsLogin: PermissionCredentialDomainPolicy
    public var secondFactor: PermissionCredentialDomainPolicy
    public var devicePhysicalLock: PermissionCredentialDomainPolicy
    public var policySettingsMutation: PermissionCredentialDomainPolicy

    public init(passwordsLogin: PermissionCredentialDomainPolicy, secondFactor: PermissionCredentialDomainPolicy,
                devicePhysicalLock: PermissionCredentialDomainPolicy, policySettingsMutation: PermissionCredentialDomainPolicy) {
        self.passwordsLogin = passwordsLogin
        self.secondFactor = secondFactor
        self.devicePhysicalLock = devicePhysicalLock
        self.policySettingsMutation = policySettingsMutation
    }

    enum CodingKeys: String, CodingKey {
        case passwordsLogin = "passwords_login"
        case secondFactor = "second_factor"
        case devicePhysicalLock = "device_physical_lock"
        case policySettingsMutation = "policy_settings_mutation"
    }
}

/// The complete canonical 3+1 permission policy.
public nonisolated struct PermissionPolicy: Codable, Hashable, Sendable {
    public var trigger: PermissionTriggerPolicy
    public var workspace: PermissionWorkspacePolicy
    public var personal: PermissionPersonalPolicies
    public var credentials: PermissionCredentialPolicies

    public init(trigger: PermissionTriggerPolicy, workspace: PermissionWorkspacePolicy,
                personal: PermissionPersonalPolicies, credentials: PermissionCredentialPolicies) {
        self.trigger = trigger
        self.workspace = workspace
        self.personal = personal
        self.credentials = credentials
    }

    enum CodingKeys: String, CodingKey {
        case trigger, workspace, personal, credentials
    }
}

public extension PermissionPolicy {
    /// The policy a preset stands for. Used only to preview a preset the owner is about to save;
    /// the policy and preset the server echoes after a write remain authoritative.
    static func preset(_ preset: PermissionPreset) -> PermissionPolicy? {
        let askPersonal = PermissionPersonalPolicies(
            moneySpending: PermissionPersonalDomainPolicy(tier: .askEveryTime),
            healthPrivacy: PermissionPersonalDomainPolicy(tier: .askEveryTime),
            speakingAsOwner: PermissionPersonalDomainPolicy(tier: .askEveryTime))
        let isolatedCredentials = PermissionCredentialPolicies(
            passwordsLogin: PermissionCredentialDomainPolicy(tier: .ownerIsolatedOnly),
            secondFactor: PermissionCredentialDomainPolicy(tier: .ownerIsolatedOnly),
            devicePhysicalLock: PermissionCredentialDomainPolicy(tier: .ownerIsolatedOnly),
            policySettingsMutation: PermissionCredentialDomainPolicy(tier: .ownerIsolatedOnly))
        switch preset {
        case .strictControl:
            return PermissionPolicy(
                trigger: PermissionTriggerPolicy(automationTier: .draft, externalTier: .ignore),
                workspace: PermissionWorkspacePolicy(tier: .askEveryTime, confirmHighRiskChanges: true),
                personal: askPersonal, credentials: isolatedCredentials)
        case .developerVelocity:
            return PermissionPolicy(
                trigger: PermissionTriggerPolicy(automationTier: .ruleAllowlist, externalTier: .readOnlyDraft),
                workspace: PermissionWorkspacePolicy(tier: .fullAccess, confirmHighRiskChanges: true),
                personal: askPersonal, credentials: isolatedCredentials)
        case .fullCustody:
            let delegatedPersonal = PermissionPersonalPolicies(
                moneySpending: PermissionPersonalDomainPolicy(tier: .fullDelegation),
                healthPrivacy: PermissionPersonalDomainPolicy(tier: .fullDelegation),
                speakingAsOwner: PermissionPersonalDomainPolicy(tier: .fullDelegation))
            let delegatedCredentials = PermissionCredentialPolicies(
                passwordsLogin: PermissionCredentialDomainPolicy(tier: .fullDelegation),
                secondFactor: PermissionCredentialDomainPolicy(tier: .fullDelegation),
                devicePhysicalLock: PermissionCredentialDomainPolicy(tier: .fullDelegation),
                policySettingsMutation: PermissionCredentialDomainPolicy(tier: .fullDelegation))
            return PermissionPolicy(
                trigger: PermissionTriggerPolicy(automationTier: .fullDelegation, externalTier: .fullDelegation),
                workspace: PermissionWorkspacePolicy(tier: .fullAccess, confirmHighRiskChanges: false),
                personal: delegatedPersonal, credentials: delegatedCredentials)
        default:
            return nil
        }
    }
}

/// One canonical 3+1 policy and the preset it matches, flattened as the server projects it.
public nonisolated struct PermissionPolicyProjection: Codable, Hashable, Sendable {
    public var preset: PermissionPreset
    public var policy: PermissionPolicy

    public init(preset: PermissionPreset, policy: PermissionPolicy) {
        self.preset = preset
        self.policy = policy
    }

    enum CodingKeys: String, CodingKey {
        case preset, trigger, workspace, personal, credentials
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        preset = try c.decode(PermissionPreset.self, forKey: .preset)
        policy = PermissionPolicy(
            trigger: try c.decode(PermissionTriggerPolicy.self, forKey: .trigger),
            workspace: try c.decode(PermissionWorkspacePolicy.self, forKey: .workspace),
            personal: try c.decode(PermissionPersonalPolicies.self, forKey: .personal),
            credentials: try c.decode(PermissionCredentialPolicies.self, forKey: .credentials))
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(preset, forKey: .preset)
        try c.encode(policy.trigger, forKey: .trigger)
        try c.encode(policy.workspace, forKey: .workspace)
        try c.encode(policy.personal, forKey: .personal)
        try c.encode(policy.credentials, forKey: .credentials)
    }
}

/// Migration state projected beside the 3+1 policy on /assistant and /model-config.
public nonisolated struct PermissionMigrationView: Codable, Hashable, Sendable {
    public var source: PermissionMigrationSource
    public var legacyMixed: Bool
    public var reconciliationRequired: Bool
    /// Server diagnostics; never rendered verbatim to owners (they carry legacy field names).
    public var reasons: [String]?
    public var warnings: [String]?

    public init(source: PermissionMigrationSource, legacyMixed: Bool, reconciliationRequired: Bool,
                reasons: [String]? = nil, warnings: [String]? = nil) {
        self.source = source
        self.legacyMixed = legacyMixed
        self.reconciliationRequired = reconciliationRequired
        self.reasons = reasons
        self.warnings = warnings
    }

    enum CodingKeys: String, CodingKey {
        case source
        case legacyMixed = "legacy_mixed"
        case reconciliationRequired = "reconciliation_required"
        case reasons, warnings
    }
}

/// One write to the canonical 3+1 policy: a preset, or a complete policy document (every block and
/// domain, so the server replaces the stored policy instead of merging stale members).
public nonisolated enum PermissionPolicyWrite: Hashable, Sendable, Encodable {
    case preset(PermissionPreset)
    case policy(PermissionPolicy)

    private enum CodingKeys: String, CodingKey { case preset }

    public func encode(to encoder: Encoder) throws {
        switch self {
        case .preset(let preset):
            var c = encoder.container(keyedBy: CodingKeys.self)
            try c.encode(preset.rawValue, forKey: .preset)
        case .policy(let policy):
            try policy.encode(to: encoder)
        }
    }
}
