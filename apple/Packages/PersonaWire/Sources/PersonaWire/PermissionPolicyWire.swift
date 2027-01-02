import Foundation

// The canonical 3+1 permission policy wire contract (RFC #51621, Phase 1B server projection).
// Mirrors `server/internal/permissionmodel/modelwire/model.go` and
// `server/internal/assistantwire/permission_tier_state.go`:
//   - one trigger trust axis (automation rules and untrusted external input),
//   - three capability tracks (workspace & device, outward & personal domains, credentials & sovereignty),
//   - the three preset profiles and the server-derived `custom` projection,
//   - the migration view projected beside the policy on /assistant and /model-config.
// Raw string wrappers and retained unknown JSON members keep values a newer server may add intact, so
// decoding never fails closed on the whole assistant state and a full policy document round-trips
// unchanged without erasing newer fields during rolling upgrades.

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

/// A coding key for the known and retained unknown members of one wire object.
private nonisolated struct PermissionAnyKey: CodingKey {
    let stringValue: String
    var intValue: Int? { nil }

    init(_ string: String) { stringValue = string }
    init?(stringValue: String) { self.stringValue = stringValue }
    init?(intValue: Int) { nil }
}

/// A lossless JSON value for members retained from a newer server. Unlike `JSONValue`, numbers keep
/// their exact representation: 64-bit integers above 2^53 are not rounded through `Double`.
public nonisolated enum PermissionUnknownJSON: Codable, Hashable, Sendable {
    case null
    case bool(Bool)
    case int(Int64)
    case uint(UInt64)
    case decimal(Decimal)
    case double(Double)
    case string(String)
    case array([PermissionUnknownJSON])
    case object([String: PermissionUnknownJSON])

    public init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if c.decodeNil() {
            self = .null
        } else if let value = try? c.decode(Bool.self) {
            self = .bool(value)
        } else if let value = try? c.decode(Int64.self) {
            self = .int(value)
        } else if let value = try? c.decode(UInt64.self) {
            self = .uint(value)
        } else if let value = try? c.decode(Decimal.self) {
            self = .decimal(value)
        } else if let value = try? c.decode(Double.self) {
            self = .double(value)
        } else if let value = try? c.decode(String.self) {
            self = .string(value)
        } else if let value = try? c.decode([PermissionUnknownJSON].self) {
            self = .array(value)
        } else if let value = try? c.decode([String: PermissionUnknownJSON].self) {
            self = .object(value)
        } else {
            throw DecodingError.dataCorruptedError(in: c, debugDescription: "Unsupported JSON value")
        }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        switch self {
        case .null: try c.encodeNil()
        case .bool(let value): try c.encode(value)
        case .int(let value): try c.encode(value)
        case .uint(let value): try c.encode(value)
        case .decimal(let value): try c.encode(value)
        case .double(let value): try c.encode(value)
        case .string(let value): try c.encode(value)
        case .array(let value): try c.encode(value)
        case .object(let value): try c.encode(value)
        }
    }
}

private nonisolated func permissionEncodeUnknown(_ unknown: [String: PermissionUnknownJSON], known: Set<String>,
                                                into container: inout KeyedEncodingContainer<PermissionAnyKey>) throws {
    for key in unknown.keys.sorted() where !known.contains(key) {
        if let value = unknown[key] {
            try container.encode(value, forKey: PermissionAnyKey(key))
        }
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
    /// Members added by a newer server, kept verbatim and re-encoded on full-document writes.
    public var unknownFields: [String: PermissionUnknownJSON]

    public init(id: String, source: String, allowedActions: [String]? = nil, targetAllowlist: [String]? = nil,
                unknownFields: [String: PermissionUnknownJSON] = [:]) {
        self.id = id
        self.source = source
        self.allowedActions = allowedActions
        self.targetAllowlist = targetAllowlist
        self.unknownFields = unknownFields
    }

    private static let knownKeys: Set<String> = ["id", "source", "allowed_actions", "target_allowlist"]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        id = try c.decode(String.self, forKey: PermissionAnyKey("id"))
        source = try c.decode(String.self, forKey: PermissionAnyKey("source"))
        allowedActions = try c.decodeIfPresent([String].self, forKey: PermissionAnyKey("allowed_actions"))
        targetAllowlist = try c.decodeIfPresent([String].self, forKey: PermissionAnyKey("target_allowlist"))
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        unknownFields = unknown
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encode(id, forKey: PermissionAnyKey("id"))
        try c.encode(source, forKey: PermissionAnyKey("source"))
        try c.encodeIfPresent(allowedActions, forKey: PermissionAnyKey("allowed_actions"))
        try c.encodeIfPresent(targetAllowlist, forKey: PermissionAnyKey("target_allowlist"))
        try permissionEncodeUnknown(unknownFields, known: Self.knownKeys, into: &c)
    }
}

/// Axis 1's configuration.
public nonisolated struct PermissionTriggerPolicy: Codable, Hashable, Sendable {
    public var automationTier: PermissionAutomationTier
    public var externalTier: PermissionExternalTier
    public var automationRules: [PermissionAutomationRule]?
    public var externalAllowedActions: [String]?
    /// Members added by a newer server, kept verbatim and re-encoded on full-document writes.
    public var unknownFields: [String: PermissionUnknownJSON]

    public init(automationTier: PermissionAutomationTier, externalTier: PermissionExternalTier,
                automationRules: [PermissionAutomationRule]? = nil, externalAllowedActions: [String]? = nil,
                unknownFields: [String: PermissionUnknownJSON] = [:]) {
        self.automationTier = automationTier
        self.externalTier = externalTier
        self.automationRules = automationRules
        self.externalAllowedActions = externalAllowedActions
        self.unknownFields = unknownFields
    }

    private static let knownKeys: Set<String> = ["automation_tier", "external_tier", "automation_rules", "external_allowed_actions"]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        automationTier = try c.decode(PermissionAutomationTier.self, forKey: PermissionAnyKey("automation_tier"))
        externalTier = try c.decode(PermissionExternalTier.self, forKey: PermissionAnyKey("external_tier"))
        automationRules = try c.decodeIfPresent([PermissionAutomationRule].self, forKey: PermissionAnyKey("automation_rules"))
        externalAllowedActions = try c.decodeIfPresent([String].self, forKey: PermissionAnyKey("external_allowed_actions"))
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        unknownFields = unknown
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encode(automationTier, forKey: PermissionAnyKey("automation_tier"))
        try c.encode(externalTier, forKey: PermissionAnyKey("external_tier"))
        try c.encodeIfPresent(automationRules, forKey: PermissionAnyKey("automation_rules"))
        try c.encodeIfPresent(externalAllowedActions, forKey: PermissionAnyKey("external_allowed_actions"))
        try permissionEncodeUnknown(unknownFields, known: Self.knownKeys, into: &c)
    }
}

/// Track 1's configuration. `confirmHighRiskChanges` is on in the default, Strict control and Developer velocity
/// presets, and may be off only under Full access.
public nonisolated struct PermissionWorkspacePolicy: Codable, Hashable, Sendable {
    public var tier: PermissionWorkspaceTier
    public var confirmHighRiskChanges: Bool
    /// Members added by a newer server, kept verbatim and re-encoded on full-document writes.
    public var unknownFields: [String: PermissionUnknownJSON]

    public init(tier: PermissionWorkspaceTier, confirmHighRiskChanges: Bool,
                unknownFields: [String: PermissionUnknownJSON] = [:]) {
        self.tier = tier
        self.confirmHighRiskChanges = confirmHighRiskChanges
        self.unknownFields = unknownFields
    }

    private static let knownKeys: Set<String> = ["tier", "confirm_high_risk_changes"]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        tier = try c.decode(PermissionWorkspaceTier.self, forKey: PermissionAnyKey("tier"))
        confirmHighRiskChanges = try c.decode(Bool.self, forKey: PermissionAnyKey("confirm_high_risk_changes"))
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        unknownFields = unknown
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encode(tier, forKey: PermissionAnyKey("tier"))
        try c.encode(confirmHighRiskChanges, forKey: PermissionAnyKey("confirm_high_risk_changes"))
        try permissionEncodeUnknown(unknownFields, known: Self.knownKeys, into: &c)
    }
}

/// Bounds one auto-within-scope personal domain. Amounts are in minor currency units.
public nonisolated struct PermissionScopeLimits: Codable, Hashable, Sendable {
    public var perTransactionCapCents: Int64?
    public var dailyCapCents: Int64?
    public var allowedMerchants: [String]?
    public var allowedChannels: [String]?
    public var allowedRecipients: [String]?
    /// Members added by a newer server, kept verbatim and re-encoded on full-document writes.
    public var unknownFields: [String: PermissionUnknownJSON]

    public init(perTransactionCapCents: Int64? = nil, dailyCapCents: Int64? = nil,
                allowedMerchants: [String]? = nil, allowedChannels: [String]? = nil,
                allowedRecipients: [String]? = nil, unknownFields: [String: PermissionUnknownJSON] = [:]) {
        self.perTransactionCapCents = perTransactionCapCents
        self.dailyCapCents = dailyCapCents
        self.allowedMerchants = allowedMerchants
        self.allowedChannels = allowedChannels
        self.allowedRecipients = allowedRecipients
        self.unknownFields = unknownFields
    }

    private static let knownKeys: Set<String> = [
        "per_transaction_cap_cents", "daily_cap_cents", "allowed_merchants", "allowed_channels", "allowed_recipients",
    ]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        perTransactionCapCents = try c.decodeIfPresent(Int64.self, forKey: PermissionAnyKey("per_transaction_cap_cents"))
        dailyCapCents = try c.decodeIfPresent(Int64.self, forKey: PermissionAnyKey("daily_cap_cents"))
        allowedMerchants = try c.decodeIfPresent([String].self, forKey: PermissionAnyKey("allowed_merchants"))
        allowedChannels = try c.decodeIfPresent([String].self, forKey: PermissionAnyKey("allowed_channels"))
        allowedRecipients = try c.decodeIfPresent([String].self, forKey: PermissionAnyKey("allowed_recipients"))
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        unknownFields = unknown
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encodeIfPresent(perTransactionCapCents, forKey: PermissionAnyKey("per_transaction_cap_cents"))
        try c.encodeIfPresent(dailyCapCents, forKey: PermissionAnyKey("daily_cap_cents"))
        try c.encodeIfPresent(allowedMerchants, forKey: PermissionAnyKey("allowed_merchants"))
        try c.encodeIfPresent(allowedChannels, forKey: PermissionAnyKey("allowed_channels"))
        try c.encodeIfPresent(allowedRecipients, forKey: PermissionAnyKey("allowed_recipients"))
        try permissionEncodeUnknown(unknownFields, known: Self.knownKeys, into: &c)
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
    /// Members added by a newer server, kept verbatim and re-encoded on full-document writes.
    public var unknownFields: [String: PermissionUnknownJSON]

    public init(tier: PermissionPersonalTier, scope: PermissionScopeLimits = PermissionScopeLimits(),
                unknownFields: [String: PermissionUnknownJSON] = [:]) {
        self.tier = tier
        self.scope = scope
        self.unknownFields = unknownFields
    }

    private static let knownKeys: Set<String> = ["tier", "scope"]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        tier = try c.decode(PermissionPersonalTier.self, forKey: PermissionAnyKey("tier"))
        scope = try c.decodeIfPresent(PermissionScopeLimits.self, forKey: PermissionAnyKey("scope")) ?? PermissionScopeLimits()
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        unknownFields = unknown
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encode(tier, forKey: PermissionAnyKey("tier"))
        try c.encode(scope, forKey: PermissionAnyKey("scope"))
        try permissionEncodeUnknown(unknownFields, known: Self.knownKeys, into: &c)
    }
}

/// The three independent Track 2 sub-domains.
public nonisolated struct PermissionPersonalPolicies: Codable, Hashable, Sendable {
    public var moneySpending: PermissionPersonalDomainPolicy
    public var healthPrivacy: PermissionPersonalDomainPolicy
    public var speakingAsOwner: PermissionPersonalDomainPolicy
    /// Members added by a newer server, kept verbatim and re-encoded on full-document writes.
    public var unknownFields: [String: PermissionUnknownJSON]

    public init(moneySpending: PermissionPersonalDomainPolicy, healthPrivacy: PermissionPersonalDomainPolicy,
                speakingAsOwner: PermissionPersonalDomainPolicy, unknownFields: [String: PermissionUnknownJSON] = [:]) {
        self.moneySpending = moneySpending
        self.healthPrivacy = healthPrivacy
        self.speakingAsOwner = speakingAsOwner
        self.unknownFields = unknownFields
    }

    private static let knownKeys: Set<String> = ["money_spending", "health_privacy", "speaking_as_owner"]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        moneySpending = try c.decode(PermissionPersonalDomainPolicy.self, forKey: PermissionAnyKey("money_spending"))
        healthPrivacy = try c.decode(PermissionPersonalDomainPolicy.self, forKey: PermissionAnyKey("health_privacy"))
        speakingAsOwner = try c.decode(PermissionPersonalDomainPolicy.self, forKey: PermissionAnyKey("speaking_as_owner"))
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        unknownFields = unknown
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encode(moneySpending, forKey: PermissionAnyKey("money_spending"))
        try c.encode(healthPrivacy, forKey: PermissionAnyKey("health_privacy"))
        try c.encode(speakingAsOwner, forKey: PermissionAnyKey("speaking_as_owner"))
        try permissionEncodeUnknown(unknownFields, known: Self.knownKeys, into: &c)
    }
}

/// One Track 3 sub-domain's tier and allowed vault targets.
public nonisolated struct PermissionCredentialDomainPolicy: Codable, Hashable, Sendable {
    public var tier: PermissionCredentialTier
    public var allowedVaultTargets: [String]?
    /// Members added by a newer server, kept verbatim and re-encoded on full-document writes.
    public var unknownFields: [String: PermissionUnknownJSON]

    public init(tier: PermissionCredentialTier, allowedVaultTargets: [String]? = nil,
                unknownFields: [String: PermissionUnknownJSON] = [:]) {
        self.tier = tier
        self.allowedVaultTargets = allowedVaultTargets
        self.unknownFields = unknownFields
    }

    private static let knownKeys: Set<String> = ["tier", "allowed_vault_targets"]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        tier = try c.decode(PermissionCredentialTier.self, forKey: PermissionAnyKey("tier"))
        allowedVaultTargets = try c.decodeIfPresent([String].self, forKey: PermissionAnyKey("allowed_vault_targets"))
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        unknownFields = unknown
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encode(tier, forKey: PermissionAnyKey("tier"))
        try c.encodeIfPresent(allowedVaultTargets, forKey: PermissionAnyKey("allowed_vault_targets"))
        try permissionEncodeUnknown(unknownFields, known: Self.knownKeys, into: &c)
    }
}

/// The four independent Track 3 sub-domains.
public nonisolated struct PermissionCredentialPolicies: Codable, Hashable, Sendable {
    public var passwordsLogin: PermissionCredentialDomainPolicy
    public var secondFactor: PermissionCredentialDomainPolicy
    public var devicePhysicalLock: PermissionCredentialDomainPolicy
    public var policySettingsMutation: PermissionCredentialDomainPolicy
    /// Members added by a newer server, kept verbatim and re-encoded on full-document writes.
    public var unknownFields: [String: PermissionUnknownJSON]

    public init(passwordsLogin: PermissionCredentialDomainPolicy, secondFactor: PermissionCredentialDomainPolicy,
                devicePhysicalLock: PermissionCredentialDomainPolicy, policySettingsMutation: PermissionCredentialDomainPolicy,
                unknownFields: [String: PermissionUnknownJSON] = [:]) {
        self.passwordsLogin = passwordsLogin
        self.secondFactor = secondFactor
        self.devicePhysicalLock = devicePhysicalLock
        self.policySettingsMutation = policySettingsMutation
        self.unknownFields = unknownFields
    }

    private static let knownKeys: Set<String> = [
        "passwords_login", "second_factor", "device_physical_lock", "policy_settings_mutation",
    ]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        passwordsLogin = try c.decode(PermissionCredentialDomainPolicy.self, forKey: PermissionAnyKey("passwords_login"))
        secondFactor = try c.decode(PermissionCredentialDomainPolicy.self, forKey: PermissionAnyKey("second_factor"))
        devicePhysicalLock = try c.decode(PermissionCredentialDomainPolicy.self, forKey: PermissionAnyKey("device_physical_lock"))
        policySettingsMutation = try c.decode(PermissionCredentialDomainPolicy.self, forKey: PermissionAnyKey("policy_settings_mutation"))
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        unknownFields = unknown
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encode(passwordsLogin, forKey: PermissionAnyKey("passwords_login"))
        try c.encode(secondFactor, forKey: PermissionAnyKey("second_factor"))
        try c.encode(devicePhysicalLock, forKey: PermissionAnyKey("device_physical_lock"))
        try c.encode(policySettingsMutation, forKey: PermissionAnyKey("policy_settings_mutation"))
        try permissionEncodeUnknown(unknownFields, known: Self.knownKeys, into: &c)
    }
}

/// The complete canonical 3+1 permission policy.
public nonisolated struct PermissionPolicy: Codable, Hashable, Sendable {
    public var trigger: PermissionTriggerPolicy
    public var workspace: PermissionWorkspacePolicy
    public var personal: PermissionPersonalPolicies
    public var credentials: PermissionCredentialPolicies
    /// Members added by a newer server (for example a new block), kept verbatim and re-encoded on writes.
    public var unknownFields: [String: PermissionUnknownJSON]

    public init(trigger: PermissionTriggerPolicy, workspace: PermissionWorkspacePolicy,
                personal: PermissionPersonalPolicies, credentials: PermissionCredentialPolicies,
                unknownFields: [String: PermissionUnknownJSON] = [:]) {
        self.trigger = trigger
        self.workspace = workspace
        self.personal = personal
        self.credentials = credentials
        self.unknownFields = unknownFields
    }

    private static let knownKeys: Set<String> = ["trigger", "workspace", "personal", "credentials"]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        trigger = try c.decode(PermissionTriggerPolicy.self, forKey: PermissionAnyKey("trigger"))
        workspace = try c.decode(PermissionWorkspacePolicy.self, forKey: PermissionAnyKey("workspace"))
        personal = try c.decode(PermissionPersonalPolicies.self, forKey: PermissionAnyKey("personal"))
        credentials = try c.decode(PermissionCredentialPolicies.self, forKey: PermissionAnyKey("credentials"))
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        unknownFields = unknown
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encode(trigger, forKey: PermissionAnyKey("trigger"))
        try c.encode(workspace, forKey: PermissionAnyKey("workspace"))
        try c.encode(personal, forKey: PermissionAnyKey("personal"))
        try c.encode(credentials, forKey: PermissionAnyKey("credentials"))
        try permissionEncodeUnknown(unknownFields, known: Self.knownKeys, into: &c)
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

    private static let knownKeys: Set<String> = ["preset", "trigger", "workspace", "personal", "credentials"]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: PermissionAnyKey.self)
        preset = try c.decode(PermissionPreset.self, forKey: PermissionAnyKey("preset"))
        let trigger = try c.decode(PermissionTriggerPolicy.self, forKey: PermissionAnyKey("trigger"))
        let workspace = try c.decode(PermissionWorkspacePolicy.self, forKey: PermissionAnyKey("workspace"))
        let personal = try c.decode(PermissionPersonalPolicies.self, forKey: PermissionAnyKey("personal"))
        let credentials = try c.decode(PermissionCredentialPolicies.self, forKey: PermissionAnyKey("credentials"))
        var unknown: [String: PermissionUnknownJSON] = [:]
        for key in c.allKeys where !Self.knownKeys.contains(key.stringValue) {
            unknown[key.stringValue] = try c.decode(PermissionUnknownJSON.self, forKey: key)
        }
        policy = PermissionPolicy(trigger: trigger, workspace: workspace, personal: personal,
                                  credentials: credentials, unknownFields: unknown)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: PermissionAnyKey.self)
        try c.encode(preset, forKey: PermissionAnyKey("preset"))
        try c.encode(policy.trigger, forKey: PermissionAnyKey("trigger"))
        try c.encode(policy.workspace, forKey: PermissionAnyKey("workspace"))
        try c.encode(policy.personal, forKey: PermissionAnyKey("personal"))
        try c.encode(policy.credentials, forKey: PermissionAnyKey("credentials"))
        try permissionEncodeUnknown(policy.unknownFields, known: Self.knownKeys, into: &c)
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
/// domain, so the server replaces the stored policy instead of merging stale members). Unknown
/// members retained from a newer server are re-emitted with the document.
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
