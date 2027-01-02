import PersonaWire
import Observation
import SwiftUI

/// Unified model backing Settings › Permissions across iOS and macOS:
/// 1. Agent default permission (`agent.new`)
/// 2. Who handles requests for confirmation (`agent_card_supervision` / legacy `agent_cards_to_owner`)
/// 3. Dispatch role permission exceptions (`/api/v1/model-roles`)
/// 4. Persona's own permissions (`default_permission_mode` and remaining launcher purposes)
@Observable @MainActor final class AgentPermissionsModel {
    static let modelRolesFeature = "model_roles"
    static let routingScopes = ["main_only", "supervised", "all", "off"]
    static let legacyRoutingScopes = ["all", "off"]

    struct Deps {
        var api: () -> APIClient?
        var hubFeatures: () -> Set<String>
        var heldAssistant: () -> APIClient.AssistantState?
        var savedAssistant: (APIClient.AssistantState) -> Void
        var toast: (Toast) -> Void

        @MainActor static var live: Deps {
            let app = AppModel.shared
            let scope = AssistantSettingsRequestScope(app)
            return Deps(
                api: { scope.api(app) },
                hubFeatures: { app.hubFeatures },
                heldAssistant: { AssistantSettingsRequestScope(app) == scope ? app.assistantConfig : nil },
                savedAssistant: { state in if AssistantSettingsRequestScope(app) == scope { app.assistantSettingsSaved(state) } },
                toast: { app.toast = $0 }
            )
        }
    }

    struct WorkerRoleRow: Identifiable, Equatable, Sendable {
        var id: String
        var role: ModelRole
        var isDefault: Bool
        var currentMode: String
        var isException: Bool
        var isStricter: Bool
    }

    /// One pending Full access confirmation. The alert's button passes back the token it was shown with, so closing
    /// the alert before running the button never loses the owner's confirmation (#26456).
    struct FullAccessConfirmation: Equatable, Identifiable, Sendable {
        let id: UUID
        init(id: UUID = UUID()) { self.id = id }
    }

    private(set) var assistant: APIClient.AssistantState?
    private(set) var config: ModelConfiguration?
    private(set) var rolesCatalog: ModelRoles?
    private(set) var workerRoleRows: [WorkerRoleRow] = []
    private(set) var error: String?
    private(set) var loading = false
    private(set) var savingTier = false
    private(set) var savingPlainExplain = false
    private(set) var savingCoding = false
    private(set) var savingRouting = false
    private(set) var savingRole = false
    private(set) var savingPersonaDefault = false
    private(set) var savingPurpose = false
    private(set) var fullAccessConfirmShown = false
    private(set) var fullAccessConfirmation: FullAccessConfirmation?
    /// Canonical 3+1 permission policy (#51621): the saved projection comes from the server, the draft is the
    /// owner's unsaved selection on this screen. Nothing is written until the owner saves.
    private(set) var draftPolicy: PermissionPolicy?
    private(set) var draftPreset: PermissionPreset?
    private(set) var savingPolicy = false
    private(set) var policyError: String?
    private(set) var policyConfirmShown = false
    private(set) var policyConfirmation: PolicyConfirmation?
    /// Legacy orchestration policy write (older hubs without a 3+1 policy or unified tier), owned here so
    /// Permissions is the only write entry.
    private(set) var savingLegacyOrchestration = false
    private(set) var legacyOrchestrationConfirmShown = false
    private(set) var legacyOrchestrationConfirmation: LegacyOrchestrationConfirmation?
    /// True once `load` has run, so an injected model is not read again on appear.
    private(set) var hasLoaded = false

    struct PolicyConfirmation: Equatable, Identifiable, Sendable {
        let id: UUID
        let write: PermissionPolicyWrite
        let expected: PermissionPolicy
        init(id: UUID = UUID(), write: PermissionPolicyWrite, expected: PermissionPolicy) {
            self.id = id
            self.write = write
            self.expected = expected
        }
    }

    struct LegacyOrchestrationConfirmation: Equatable, Identifiable, Sendable {
        let id: UUID
        let policy: String
        init(id: UUID = UUID(), policy: String) {
            self.id = id
            self.policy = policy
        }
    }

    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private var client: APIClient?
    @ObservationIgnored private var reads = 0

    init(deps: Deps = .live) { self.deps = deps }

    private var api: APIClient? {
        if client == nil { client = deps.api()?.currentAssistantSettings() }
        return client
    }

    private var writer: APIClient? {
        guard let api else { return nil }
        if let manager = assistant?.manager, !manager.isEmpty { return api.manager(manager) }
        return api
    }

    /// Whether the page still shows the assistant a button was drawn for or a write went to. A refresh can bring in
    /// another one before the tap's job starts or while the write is out: neither is about the one shown then.
    private func stillShows(_ manager: String?) -> Bool { assistant?.manager == manager }

    // MARK: Unified four-tier permission policy (#41305, #41534, #41588)

    private var modelConfigHasTier: Bool {
        !(config?.permissionTier?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
    }

    /// The assistant view is authoritative; model-config names no assistant and keeps its last answer when it fails to
    /// refresh, so it is the fallback.
    private var rawPermissionTier: String? {
        if let t = assistant?.permissionTier?.trimmingCharacters(in: .whitespacesAndNewlines), !t.isEmpty { return t }
        if modelConfigHasTier, let t = config?.permissionTier { return t }
        return nil
    }

    var unifiedTierSupported: Bool {
        rawPermissionTier != nil
    }

    var unifiedTierExplicit: Bool {
        modelConfigHasTier || assistant?.permissionTierExplicit == true || config?.permissionTierExplicit == true
    }

    var unifiedTier: UnifiedPermissionTier {
        UnifiedPermissionTier.normalize(rawPermissionTier)
    }

    var unifiedTiers: [UnifiedPermissionTier] {
        let advertised = assistant?.permissionTiers ?? config?.permissionTiers
        let hasExplicit = assistant?.permissionTierExplicit != nil || config?.permissionTierExplicit != nil
        return UnifiedPermissionTier.selectable(
            advertised: advertised,
            currentTier: unifiedTier,
            hasExplicitField: hasExplicit
        )
    }

    var approvalPlainExplain: Bool? {
        assistant?.approvalPlainExplain
    }

    /// Picks a unified permission tier from the settings UI. Non-bypass tiers save immediately;
    /// `bypassPermissions` requires second-step owner confirmation (`confirm_autonomous: true`).
    /// When `unifiedTierExplicit == false`, even choosing the pre-highlighted tier saves it explicitly.
    /// `manager` is the assistant the button was drawn for; nothing happens once the page shows another one.
    func chooseUnifiedTier(_ next: UnifiedPermissionTier, for manager: String?) async {
        guard stillShows(manager), unifiedTierSupported, !savingTier, !fullAccessConfirmShown else { return }
        guard !unifiedTierExplicit || next != unifiedTier else { return }
        if next.requiresOwnerConfirmation {
            fullAccessConfirmation = FullAccessConfirmation()
            fullAccessConfirmShown = true
            return
        }
        fullAccessConfirmation = nil
        _ = await saveUnifiedTier(next, confirmFullAccess: false)
    }

    func confirmFullAccess(_ confirmation: FullAccessConfirmation) async {
        guard fullAccessConfirmation == confirmation else { return }
        fullAccessConfirmation = nil
        fullAccessConfirmShown = false
        _ = await saveUnifiedTier(.bypassPermissions, confirmFullAccess: true)
    }

    func fullAccessConfirmClosed() { fullAccessConfirmShown = false }

    func cancelFullAccess() {
        fullAccessConfirmation = nil
        fullAccessConfirmShown = false
    }

    @discardableResult
    func saveUnifiedTier(_ nextTier: UnifiedPermissionTier, confirmFullAccess: Bool) async -> Bool {
        guard let api = writer, !savingTier else { return false }
        savingTier = true
        error = nil
        let expectedManager = assistant?.manager
        defer { savingTier = false }
        do {
            var body = APIClient.AssistantConfigBody()
            body.permissionTier = nextTier.rawValue
            if confirmFullAccess { body.confirmAutonomous = true }
            let answer = try await api.setAssistant(body)
            guard stillShows(expectedManager) else { return false }
            let ownerMatches = (expectedManager ?? "").isEmpty || answer.manager == expectedManager
            guard ownerMatches, answer.permissionTier == nextTier.rawValue else {
                throw APIError(status: 0, message: String(localized: "The assistant did not confirm the permission level. Reload and try again. [Agent Permissions]"))
            }
            var persisted = answer
            persisted.permissionTierExplicit = true
            assistant = persisted
            if var currentConfig = config {
                currentConfig.permissionTier = answer.permissionTier
                currentConfig.permissionTierExplicit = true
                currentConfig.defaultPermissionMode = answer.defaultPermissionMode ?? nextTier.rawValue
                config = currentConfig
            }
            deps.savedAssistant(persisted)
            deps.toast(Toast(String(localized: "Permission level saved [Agent Permissions]"), style: .success))
            await load(fresh: true)
            return true
        } catch {
            guard stillShows(expectedManager) else { return false }
            self.error = error.shown ?? error.localizedDescription
            deps.toast(Toast(String(localized: "Couldn't save: \(error.shown ?? error.localizedDescription) [Agent Follow-Up]"), style: .error))
            return false
        }
    }

    func saveApprovalPlainExplain(_ on: Bool) async {
        guard let api = writer, let current = assistant, !savingPlainExplain,
              current.approvalPlainExplain != on else { return }
        savingPlainExplain = true
        let before = current
        var next = current
        next.approvalPlainExplain = on
        assistant = next
        defer { savingPlainExplain = false }
        do {
            var body = APIClient.AssistantConfigBody()
            body.approvalPlainExplain = on
            let answer = try await api.setAssistant(body)
            guard stillShows(before.manager) else { return }
            let ownerMatches = (before.manager ?? "").isEmpty || answer.manager == before.manager
            guard ownerMatches, answer.approvalPlainExplain == on else {
                throw APIError(status: 0, message: String(localized: "Couldn't confirm the new approval setting. Reload and try again. [Agent Permissions]"))
            }
            assistant = answer
            deps.savedAssistant(answer)
        } catch {
            guard stillShows(before.manager) else { return }
            assistant = before
            deps.toast(Toast(String(localized: "Couldn't save: \(error.shown ?? error.localizedDescription) [Agent Follow-Up]"), style: .error))
        }
    }

    var editablePurposes: [ModelPurpose] {
        (config?.purposes ?? []).filter { $0.kind == "launcher" && $0.id != "meeting.room" && $0.supports("permission_mode") }
    }

    var codingPurpose: ModelPurpose? {
        editablePurposes.first { $0.id == "agent.new" }
    }

    var personaPurposes: [ModelPurpose] {
        editablePurposes.filter { $0.id != "agent.new" }
    }

    var codingEffectiveMode: String {
        guard let coding = codingPurpose else { return "" }
        if let ep = coding.effectivePermission { return ep.mode ?? "" }
        return coding.effective.permissionMode ?? ""
    }

    var codingSavedMode: String {
        codingPurpose?.override.permissionMode ?? ""
    }

    var codingModeOptions: [SessionModes.Option] {
        guard let coding = codingPurpose else { return [] }
        return modeOptions(for: coding)
    }

    var personaDefaultMode: String {
        config?.defaultPermissionMode ?? assistant?.defaultPermissionMode ?? ""
    }

    var approvalRoutingModern: Bool {
        assistant?.agentCardSupervision != nil
    }

    var approvalRoutingScope: String? {
        if let scope = assistant?.agentCardSupervision { return scope }
        if let toOwner = assistant?.agentCardsToOwner { return toOwner ? "off" : "all" }
        return nil
    }

    var approvalRoutingChoices: [String] {
        approvalRoutingModern ? Self.routingScopes : Self.legacyRoutingScopes
    }

    var rolesEnabled: Bool {
        deps.hubFeatures().contains(Self.modelRolesFeature) && assistant?.collaborationRoles == true
    }

    func modeOptions(for purpose: ModelPurpose) -> [SessionModes.Option] {
        guard purpose.kind == "launcher", purpose.supports("permission_mode") else { return [] }
        let providerID = purpose.effective.provider
        let provider = config?.providers.first { $0.id == providerID }
        let agent = provider?.agent ?? Self.providerAgent(provider)
        let options: [SessionModes.Option]
        if agent == "claude" {
            options = SessionModes.assistantModes
        } else if let listed = provider?.permissionModes, !listed.isEmpty {
            options = listed.map(SessionModes.listedOption)
        } else if ["omp", "traex", "pi"].contains(agent) {
            return []
        } else if agent == "cursor" {
            options = SessionModes.assistantModes.filter { $0.id != "auto" }
        } else {
            options = SessionModes.assistantModes
        }
        return purpose.id == "inbox.agent" ? options.filter { $0.id != "plan" } : options
    }

    func modeOptions(forRole role: ModelRole) -> [SessionModes.Option] {
        let provider = config?.providers.first { $0.id == "launcher.\(role.primary.launcher)" }
        let agent = provider?.agent ?? Self.providerAgent(provider)
        if agent == "claude" { return SessionModes.assistantModes }
        if let listed = provider?.permissionModes, !listed.isEmpty {
            return listed.map(SessionModes.listedOption)
        }
        if ["omp", "traex", "pi"].contains(agent) { return [] }
        if agent == "cursor" { return SessionModes.assistantModes.filter { $0.id != "auto" } }
        return SessionModes.assistantModes
    }

    func load(fresh: Bool = true) async {
        if !fullAccessConfirmShown { fullAccessConfirmation = nil }
        if !policyConfirmShown { policyConfirmation = nil }
        if !legacyOrchestrationConfirmShown { legacyOrchestrationConfirmation = nil }
        if assistant == nil { assistant = deps.heldAssistant() }
        if draftPolicy == nil {
            draftPolicy = policyProjection?.policy
            draftPreset = policyProjection?.preset
        }
        defer { hasLoaded = true }
        guard let api else {
            error = String(localized: "Not connected to the hub yet")
            return
        }
        reads &+= 1
        let read = reads
        loading = config == nil && assistant == nil
        defer { if read == reads { loading = false } }
        do {
            async let assistantTask = api.assistant()
            async let configTask = api.modelConfiguration(view: "inheritance")
            let loadedAssistant = try await assistantTask
            let loadedConfig = try? await configTask
            guard read == reads else { return }
            // The default assistant's requests name none, so after the hub's default changed this answer is another
            // assistant's. The draft, the open confirmations and the catalog were the previous one's (#53007).
            if assistant?.manager != loadedAssistant.manager {
                cancelFullAccess()
                cancelPolicyEscalation()
                draftPolicy = nil
                policyError = nil
                config = nil
            }
            // Recheck dirtiness after the await so an edit made while the refresh was in flight is kept.
            let draftWasDirty = hasUnsavedPolicyChanges
            assistant = loadedAssistant
            if let loadedConfig { config = loadedConfig }
            if draftPolicy == nil || !draftWasDirty {
                draftPolicy = policyProjection?.policy
                draftPreset = policyProjection?.preset
            }
            error = nil
            if !unifiedTierSupported,
               deps.hubFeatures().contains(Self.modelRolesFeature), loadedAssistant.collaborationRoles == true {
                let roleClient = loadedAssistant.manager.flatMap { $0.isEmpty ? nil : api.manager($0) } ?? api
                if let catalog = try? await roleClient.modelRoles(), read == reads {
                    rolesCatalog = catalog
                }
            } else {
                rolesCatalog = nil
            }
            rebuildWorkerRoles()
        } catch {
            guard read == reads, !error.isCancellation else { return }
            self.error = error.shown ?? String(localized: "Can't reach the hub")
        }
    }

    func saveCodingDefault(_ mode: String) async -> Bool {
        guard !unifiedTierSupported, let api = writer, let purpose = codingPurpose, !savingCoding else { return false }
        savingCoding = true
        defer { savingCoding = false }
        do {
            let patch = ModelConfigurationPatch(revision: purpose.revision,
                                                binding: ModelBinding(permissionMode: mode),
                                                fields: ["permission_mode"])
            let detail = try await api.saveModelPurpose(purpose.id, patch: patch)
            guard detail.purpose.id == purpose.id, detail.purpose.override.permissionMode == mode else {
                throw APIError(status: 0, message: String(localized: "The hub did not confirm the new-conversation permission."))
            }
            deps.toast(Toast(String(localized: "Permissions saved. Running chats keep their current mode. [Agent Permissions]"), style: .success))
            await load(fresh: true)
            return true
        } catch let apiError as APIError where apiError.status == 409 {
            await load(fresh: true)
            deps.toast(Toast(String(localized: "Permissions changed on another device. Reloaded latest settings. [Agent Permissions]"), style: .info))
            return false
        } catch {
            deps.toast(Toast(String(localized: "Couldn't save: \(error.shown ?? error.localizedDescription) [Agent Follow-Up]"), style: .error))
            return false
        }
    }

    func saveApprovalRouting(_ scope: String) async {
        guard let api = writer, let current = assistant, !savingRouting,
              approvalRoutingChoices.contains(scope), scope != approvalRoutingScope else { return }
        savingRouting = true
        let before = current
        var next = current
        if approvalRoutingModern {
            next.agentCardSupervision = scope
        } else {
            next.agentCardsToOwner = (scope == "off")
        }
        assistant = next
        defer { savingRouting = false }
        do {
            var body = APIClient.AssistantConfigBody()
            if approvalRoutingModern {
                body.agentCardSupervision = scope
            } else {
                body.agentCardsToOwner = (scope == "off")
            }
            let answer = try await api.setAssistant(body)
            guard stillShows(before.manager) else { return }
            let confirmedScope = answer.agentCardSupervision ?? answer.agentCardsToOwner.map { $0 ? "off" : "all" }
            let ownerMatches = (before.manager ?? "").isEmpty || answer.manager == before.manager
            guard ownerMatches, confirmedScope == scope else {
                throw APIError(status: 0, message: String(localized: "Couldn't confirm the new approval setting. Reload and try again. [Agent Permissions]"))
            }
            assistant = answer
            deps.savedAssistant(answer)
        } catch {
            guard stillShows(before.manager) else { return }
            assistant = before
            deps.toast(Toast(String(localized: "Couldn't save: \(error.shown ?? error.localizedDescription) [Agent Follow-Up]"), style: .error))
        }
    }

    func saveRolePermission(id: String, mode: String?) async -> Bool {
        guard !unifiedTierSupported, let api = writer, let catalog = rolesCatalog, let role = catalog.roles[id], !savingRole else { return false }
        savingRole = true
        defer { savingRole = false }
        let normalized = mode.flatMap { $0.isEmpty ? nil : $0 }
        var primary = role.primary
        primary.permissionMode = normalized
        let input = ModelRoleUpdate(
            revision: catalog.revision,
            displayName: role.displayName,
            description: role.description,
            prompt: role.prompt,
            primary: primary,
            fallbacks: role.fallbacks,
            candidatePolicy: role.candidatePolicy,
            delegationMode: role.delegationMode,
            readonly: role.readonly
        )
        do {
            let next = try await api.saveModelRole(id, input: input)
            rolesCatalog = next
            rebuildWorkerRoles()
            deps.toast(Toast(String(localized: "Role permission saved. [Agent Permissions]"), style: .success))
            return true
        } catch let apiError as APIError where apiError.status == 409 {
            await load(fresh: true)
            deps.toast(Toast(String(localized: "Roles changed on another device. Reloaded latest settings. [Agent Permissions]"), style: .info))
            return false
        } catch {
            deps.toast(Toast(String(localized: "Couldn't save: \(error.shown ?? error.localizedDescription) [Agent Follow-Up]"), style: .error))
            return false
        }
    }

    func savePersonaDefault(_ mode: String) async {
        guard !unifiedTierSupported, let api = writer, !mode.isEmpty, !savingPersonaDefault else { return }
        savingPersonaDefault = true
        defer { savingPersonaDefault = false }
        do {
            var body = APIClient.AssistantConfigBody()
            body.defaultPermissionMode = mode
            let answer = try await api.setAssistant(body)
            guard answer.defaultPermissionMode == mode else {
                throw APIError(status: 0, message: String(localized: "The hub did not confirm the new-conversation permission."))
            }
            assistant = answer
            if var currentConfig = config {
                currentConfig.defaultPermissionMode = answer.defaultPermissionMode
                config = currentConfig
            }
            deps.savedAssistant(answer)
            deps.toast(Toast(String(localized: "Persona default permission saved. [Agent Permissions]"), style: .success))
        } catch {
            deps.toast(Toast(String(localized: "Couldn't save: \(error.shown ?? error.localizedDescription) [Agent Follow-Up]"), style: .error))
        }
    }

    func savePurposePermission(_ purpose: ModelPurpose, mode: String?) async -> Bool {
        guard !unifiedTierSupported, let api = writer, !savingPurpose else { return false }
        savingPurpose = true
        defer { savingPurpose = false }
        let normalized = mode.flatMap { $0.isEmpty ? nil : $0 }
        do {
            let patch = ModelConfigurationPatch(revision: purpose.revision,
                                                binding: ModelBinding(permissionMode: normalized),
                                                fields: ["permission_mode"])
            _ = try await api.saveModelPurpose(purpose.id, patch: patch)
            deps.toast(Toast(String(localized: "Permissions saved. Running chats keep their current mode. [Agent Permissions]"), style: .success))
            await load(fresh: true)
            return true
        } catch let apiError as APIError where apiError.status == 409 {
            await load(fresh: true)
            deps.toast(Toast(String(localized: "Permissions changed on another device. Reloaded latest settings. [Agent Permissions]"), style: .info))
            return false
        } catch {
            deps.toast(Toast(String(localized: "Couldn't save: \(error.shown ?? error.localizedDescription) [Agent Follow-Up]"), style: .error))
            return false
        }
    }

    private func rebuildWorkerRoles() {
        guard let catalog = rolesCatalog else {
            workerRoleRows = []
            return
        }
        let defaultMode = codingEffectiveMode.isEmpty ? nil : codingEffectiveMode
        let defaultRole = catalog.effectiveDefaultRole
        workerRoleRows = catalog.roles
            .filter { !$0.value.isSystem(id: $0.key) && !$0.value.inherited }
            .sorted { a, b in
                let aDefault = a.key == defaultRole
                let bDefault = b.key == defaultRole
                if aDefault != bDefault { return aDefault }
                return a.key < b.key
            }
            .map { id, role in
                let current = role.primary.permissionMode ?? ""
                let exception = !role.readonly && !current.isEmpty && current != defaultMode
                let stricter = exception && AgentPermissionCopy.isStricter(current, than: defaultMode)
                return WorkerRoleRow(
                    id: id,
                    role: role,
                    isDefault: id == defaultRole,
                    currentMode: current,
                    isException: exception,
                    isStricter: stricter
                )
            }
    }

    private static func providerAgent(_ provider: ModelProvider?) -> String {
        switch provider?.id ?? "" {
        case "launcher.codex": "codex"
        case "launcher.agy": "agy"
        case "launcher.cursor": "cursor"
        case "launcher.omp": "omp"
        case "launcher.traex": "traex"
        default: "claude"
        }
    }

    static func routingTitle(_ scope: String) -> String {
        switch scope {
        case "main_only": String(localized: "Supervisor first: dispatched agents and main chat tasks (default) [Agent Permissions]")
        case "supervised": String(localized: "Supervisor first: dispatched agents and supervised tasks [Agent Permissions]")
        case "all": String(localized: "Supervisor first: all agents [Agent Permissions]")
        case "off": String(localized: "Ask me directly [Agent Permissions]")
        default: scope
        }
    }

    static func routingHint(_ scope: String) -> String {
        switch scope {
        case "main_only": String(localized: "Agents started by Persona ask a supervisor first. Agents you start yourself do so only on supervised tasks from the main chat. [Agent Permissions]")
        case "supervised": String(localized: "Agents started by Persona and agents on any supervised task ask a supervisor first. Other agents ask you directly. [Agent Permissions]")
        case "all": String(localized: "All agents ask a supervisor first. The main chat handles requests from standalone agents. [Agent Permissions]")
        case "off": String(localized: "Agents ask you directly. The supervisor no longer answers on your behalf. [Agent Permissions]")
        default: ""
        }
    }
    static func unifiedTierDetail(_ tier: UnifiedPermissionTier) -> String {
        switch tier {
        case .default:
            String(localized: "Agents ask before editing files or running commands; Assistant proceeds step-by-step and confirms sensitive, reversible, outward, or irreversible actions. [Agent Permissions]")
        case .acceptEdits:
            String(localized: "Agents automatically allow file edits while still asking before running commands (engines without Auto accept edits fall back safely to Ask per request); Assistant keeps step-by-step confirmations. [Agent Permissions]")
        case .auto:
            String(localized: "Agents evaluate risk and auto-approve safe operations (engines without Auto-review fall back safely to Ask per request); Assistant auto-approves low-risk internal reversible settings while still confirming outward, irreversible, and login/credential actions. [Agent Permissions]")
        case .bypassPermissions:
            String(localized: "Agents edit files and run commands without prompts, and Assistant enters high-autonomy mode. Passwords, sign-in forms, physical locks, read-only tasks, and untrusted-origin boundaries remain enforced. [Agent Permissions]")
        }
    }

    static var fullAccessConfirmationMessage: String {
        [
            String(localized: "Agents will edit files and run commands without confirmation prompts, and Assistant will handle most task decisions automatically. [Agent Permissions]"),
            String(localized: "• Passwords, sign-in forms, 2FA challenges, and physical locks always require your confirmation. [Agent Permissions]"),
            String(localized: "• Read-only tasks, guest/inbox isolation, and anti-self-escalation checks stay enforced. [Agent Permissions]"),
            String(localized: "• You can switch back to Ask per request, Auto accept edits, or Auto-review anytime. [Agent Permissions]"),
        ].joined(separator: "\n\n")
    }

    // MARK: Canonical 3+1 permission policy (#51621)

    /// The server-derived 3+1 policy projection. The assistant view is authoritative; model-config is the fallback.
    var policyProjection: PermissionPolicyProjection? {
        if let projection = assistant?.permissionPolicy, !projection.preset.rawValue.isEmpty { return projection }
        if let projection = config?.permissionPolicy, !projection.preset.rawValue.isEmpty { return projection }
        return nil
    }

    var policyMigration: PermissionMigrationView? {
        if assistant?.permissionPolicy != nil { return assistant?.permissionMigration }
        return config?.permissionMigration
    }

    var savedPolicy: PermissionPolicy? { policyProjection?.policy }
    var savedPreset: PermissionPreset? { policyProjection?.preset }
    var policySupported: Bool { savedPolicy != nil && savedPreset != nil }
    var policyMigrationNotice: PermissionPolicyCopy.MigrationNotice {
        PermissionPolicyCopy.migrationNotice(policyMigration)
    }
    var hasUnsavedPolicyChanges: Bool {
        guard let saved = savedPolicy, let draft = draftPolicy else { return false }
        return draft != saved
    }
    /// A legacy mixed or reconciliation-required projection is already the stricter server policy, but the
    /// owner must confirm it once so the server persists an explicit policy document.
    var policyReconciliationPending: Bool {
        policySupported && policyMigrationNotice != .none
    }
    var policySaveEnabled: Bool {
        policySupported && (hasUnsavedPolicyChanges || policyReconciliationPending) && !savingPolicy
    }

    /// Read-only Automation view state derived from the saved server policy.
    var automationSummary: PermissionAutomationSummary {
        PermissionAutomationSummary(projection: policyProjection, migration: policyMigration,
                                    legacyOrchestrationPolicy: assistant?.orchestrationPolicy)
    }

    /// What a control of the 3+1 page edits, when it was drawn for `manager`: nothing once the page shows another
    /// assistant, whose draft it would change.
    func editing(for manager: String?) -> AgentPermissionsModel? { stillShows(manager) ? self : nil }

    /// Selects one of the three presets in the unsaved draft. Nothing is written until `savePolicyDraft`.
    func selectPreset(_ preset: PermissionPreset) {
        guard policySupported, preset.isSelectable, !savingPolicy, let policy = PermissionPolicy.preset(preset) else { return }
        draftPolicy = policy
        draftPreset = preset
        policyError = nil
    }

    /// Applies one local edit to the unsaved draft; editing a preset turns the draft into a custom policy.
    func updatePolicy(_ transform: (inout PermissionPolicy) -> Void) {
        guard policySupported, var draft = draftPolicy, !savingPolicy else { return }
        transform(&draft)
        draftPolicy = draft
        if let preset = draftPreset, let presetPolicy = PermissionPolicy.preset(preset), presetPolicy != draft {
            draftPreset = nil
        }
        policyError = nil
    }

    func setWorkspaceTier(_ tier: PermissionWorkspaceTier) {
        updatePolicy { policy in
            policy.workspace.tier = tier
            // High-risk confirmation may be off only under Full access; moving away restores it.
            if tier != .fullAccess { policy.workspace.confirmHighRiskChanges = true }
        }
    }

    func setConfirmHighRisk(_ on: Bool) {
        updatePolicy { policy in
            guard policy.workspace.tier == .fullAccess else { return }
            policy.workspace.confirmHighRiskChanges = on
        }
    }

    func setPersonalTier(_ domain: PermissionPersonalDomain, _ tier: PermissionPersonalTier) {
        updatePolicy { domain.setTier(tier, in: &$0) }
    }

    func setCredentialTier(_ domain: PermissionCredentialDomain, _ tier: PermissionCredentialTier) {
        updatePolicy { domain.setTier(tier, in: &$0) }
    }

    func setAutomationTier(_ tier: PermissionAutomationTier) {
        updatePolicy { $0.trigger.automationTier = tier }
    }

    func setExternalTier(_ tier: PermissionExternalTier) {
        updatePolicy { $0.trigger.externalTier = tier }
    }

    func discardPolicyDraft() {
        guard !savingPolicy else { return }
        draftPolicy = savedPolicy
        draftPreset = savedPreset
        policyError = nil
        policyConfirmation = nil
        policyConfirmShown = false
    }

    /// Saves the draft to the server. A preset selection writes the preset; any other draft writes the complete
    /// policy document. The server decides whether the change widens authority: an unconfirmed escalation answers
    /// `permission_policy_confirmation_required` and opens the owner confirmation.
    /// `manager` is the assistant the button was drawn for; nothing is saved once the page shows another one.
    @discardableResult
    func savePolicyDraft(for manager: String?) async -> Bool {
        guard stillShows(manager), let saved = savedPolicy, let draft = draftPolicy, !savingPolicy else { return false }
        let changed = draft != saved
        guard changed || policyReconciliationPending else { return false }
        let write: PermissionPolicyWrite
        if changed, let preset = draftPreset, preset.isSelectable, PermissionPolicy.preset(preset) == draft {
            write = .preset(preset)
        } else {
            // An unchanged pending reconciliation writes the complete document so the server persists an
            // explicit policy instead of leaving the legacy projection in place.
            write = .policy(draft)
        }
        return await sendPolicy(write, expected: draft, confirmed: false)
    }

    private func sendPolicy(_ write: PermissionPolicyWrite, expected: PermissionPolicy, confirmed: Bool) async -> Bool {
        guard let api = writer, !savingPolicy else { return false }
        savingPolicy = true
        policyError = nil
        defer { savingPolicy = false }
        let expectedManager = assistant?.manager
        do {
            var body = APIClient.AssistantConfigBody()
            body.permissionPolicy = write
            if confirmed { body.confirmAutonomous = true }
            let answer = try await api.setAssistant(body)
            guard stillShows(expectedManager) else { return false }
            let ownerMatches = (expectedManager ?? "").isEmpty || answer.manager == expectedManager
            guard ownerMatches, let echoed = answer.permissionPolicy, echoed.policy == expected else {
                throw APIError(status: 0, message: String(localized: "The assistant did not confirm the permission policy. Reload and try again. [Agent Permissions]"))
            }
            if case .preset(let requested) = write, echoed.preset != requested {
                throw APIError(status: 0, message: String(localized: "The assistant did not confirm the permission policy. Reload and try again. [Agent Permissions]"))
            }
            assistant = answer
            if var currentConfig = config {
                currentConfig.permissionPolicyRaw = LenientPermissionPolicyProjection(value: echoed)
                if let migration = answer.permissionMigration {
                    currentConfig.permissionMigrationRaw = LenientPermissionMigrationView(value: migration)
                }
                config = currentConfig
            }
            draftPolicy = echoed.policy
            draftPreset = echoed.preset
            policyConfirmation = nil
            policyConfirmShown = false
            deps.savedAssistant(answer)
            deps.toast(Toast(PermissionPolicyCopy.permissionsSaved, style: .success))
            await load(fresh: true)
            return true
        } catch let apiError as APIError where apiError.status == 400
                    && apiError.fields["code"] == "permission_policy_confirmation_required" && !confirmed {
            guard stillShows(expectedManager) else { return false }
            policyConfirmation = PolicyConfirmation(write: write, expected: expected)
            policyConfirmShown = true
            return false
        } catch {
            guard stillShows(expectedManager) else { return false }
            policyError = error.shown ?? error.localizedDescription
            deps.toast(Toast(String(localized: "Couldn't save: \(error.shown ?? error.localizedDescription) [Agent Follow-Up]"), style: .error))
            return false
        }
    }

    func confirmPolicyEscalation(_ confirmation: PolicyConfirmation) async {
        guard policyConfirmation == confirmation else { return }
        policyConfirmation = nil
        policyConfirmShown = false
        _ = await sendPolicy(confirmation.write, expected: confirmation.expected, confirmed: true)
    }

    func cancelPolicyEscalation() {
        policyConfirmation = nil
        policyConfirmShown = false
    }

    func policyConfirmClosed() { policyConfirmShown = false }

    // MARK: Legacy orchestration write (older hubs)

    /// Older hubs store task orchestration in a separate field. The Permissions home owns that write so the
    /// Automation page stays a read-only derived display.
    var legacyOrchestrationPolicy: String? {
        guard !policySupported, !unifiedTierSupported,
              let raw = assistant?.orchestrationPolicy?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else { return nil }
        return raw == "model_led" ? AgentFollowUpText.guidedPolicy : raw
    }

    var legacyOrchestrationSupported: Bool { legacyOrchestrationPolicy != nil }

    func chooseLegacyOrchestrationPolicy(_ policy: String) async {
        guard let current = legacyOrchestrationPolicy, policy != current,
              AgentFollowUpText.orchestrationPolicies.contains(policy),
              !savingLegacyOrchestration, !legacyOrchestrationConfirmShown else { return }
        if policy == AgentFollowUpText.autonomousPolicy {
            legacyOrchestrationConfirmation = LegacyOrchestrationConfirmation(policy: policy)
            legacyOrchestrationConfirmShown = true
            return
        }
        legacyOrchestrationConfirmation = nil
        _ = await sendLegacyOrchestration(policy, confirmAutonomous: false)
    }

    func confirmLegacyOrchestration(_ confirmation: LegacyOrchestrationConfirmation) async {
        guard legacyOrchestrationConfirmation == confirmation else { return }
        legacyOrchestrationConfirmation = nil
        legacyOrchestrationConfirmShown = false
        _ = await sendLegacyOrchestration(confirmation.policy, confirmAutonomous: true)
    }

    func cancelLegacyOrchestration() {
        legacyOrchestrationConfirmation = nil
        legacyOrchestrationConfirmShown = false
    }

    func legacyOrchestrationConfirmClosed() { legacyOrchestrationConfirmShown = false }

    @discardableResult
    private func sendLegacyOrchestration(_ policy: String, confirmAutonomous: Bool) async -> Bool {
        guard let api = writer, let before = assistant, !savingLegacyOrchestration else { return false }
        savingLegacyOrchestration = true
        defer { savingLegacyOrchestration = false }
        do {
            var body = APIClient.AssistantConfigBody()
            body.orchestrationPolicy = policy
            if confirmAutonomous && policy == AgentFollowUpText.autonomousPolicy { body.confirmAutonomous = true }
            let answer = try await api.setAssistant(body)
            let ownerMatches = (before.manager ?? "").isEmpty || answer.manager == before.manager
            guard ownerMatches, answer.orchestrationPolicy == policy else {
                throw APIError(status: 0, message: String(localized: "The assistant did not confirm the task orchestration policy. Reload before trying again. [Agent Follow-Up]"))
            }
            assistant = answer
            deps.savedAssistant(answer)
            deps.toast(Toast(String(localized: "Task orchestration saved. [Agent Permissions]"), style: .success))
            return true
        } catch {
            deps.toast(Toast(String(localized: "Couldn't save: \(error.shown ?? error.localizedDescription) [Agent Follow-Up]"), style: .error))
            return false
        }
    }
}

/// Unified sections inside Settings › Permissions (and the direction sheet's DefaultPermissionsView).
struct AgentPermissionsSections: View {
    var injectedModel: AgentPermissionsModel? = nil
    @State private var ownModel = AgentPermissionsModel()
    private var model: AgentPermissionsModel { injectedModel ?? ownModel }
    @State private var codingDraft: String? = nil
    @State private var editingPurpose: ModelPurpose? = nil
    @State private var editingRole: AgentPermissionsModel.WorkerRoleRow? = nil
    @State private var personaDefaultExpanded = false
    @State private var expandedInitialized = false

    var body: some View {
        Group {
            if let error = model.error, model.config == nil, model.assistant == nil {
                Section {
                    Label(error, systemImage: Theme.Icon.error)
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.danger)
                    Button("Reload [Lark Chat Pins View 7bdd5c]") { Task { await model.load(fresh: true) } }
                        .lineLimit(1)
                }
            } else if model.loading && model.config == nil && model.assistant == nil {
                Section {
                    ProgressView()
                        .frame(maxWidth: .infinity)
                        .padding(.vertical, Theme.Space.xl)
                }
            } else if model.policySupported {
                Permissions3Plus1Section(model: model)
                if let scope = model.approvalRoutingScope {
                    approvalRoutingSection(scope)
                }
                if let explain = model.approvalPlainExplain {
                    approvalPlainExplainSection(explain)
                }
            } else if model.unifiedTierSupported {
                unifiedPermissionTierSection
                if let scope = model.approvalRoutingScope {
                    approvalRoutingSection(scope)
                }
                if let explain = model.approvalPlainExplain {
                    approvalPlainExplainSection(explain)
                }
            } else {
                if let coding = model.codingPurpose {
                    codingDefaultSection(coding)
                }
                if let scope = model.approvalRoutingScope {
                    approvalRoutingSection(scope)
                }
                if model.legacyOrchestrationSupported {
                    legacyOrchestrationSection
                }
                if model.rolesEnabled, !model.workerRoleRows.isEmpty {
                    rolePermissionsSection
                }
                personaPermissionsSection
            }
        }
        .task {
            if !model.hasLoaded { await model.load(fresh: true) }
            if !expandedInitialized {
                personaDefaultExpanded = model.personaDefaultMode.isEmpty
                expandedInitialized = true
            }
        }
        .alert(PermissionPolicyCopy.escalationTitle,
               isPresented: Binding(get: { model.policyConfirmShown }, set: { if !$0 { model.policyConfirmClosed() } }),
               presenting: model.policyConfirmation) { confirmation in
            Button(String(localized: "Cancel"), role: .cancel) { model.cancelPolicyEscalation() }
            Button(PermissionPolicyCopy.escalationConfirm) {
                Task { await model.confirmPolicyEscalation(confirmation) }
            }
            .accessibilityIdentifier("permission-policy-escalation-confirm")
        } message: { _ in
            Text(PermissionPolicyCopy.escalationMessage)
        }
        .alert(String(localized: "Turn On Full Autonomy?"),
               isPresented: Binding(get: { model.legacyOrchestrationConfirmShown }, set: { if !$0 { model.legacyOrchestrationConfirmClosed() } }),
               presenting: model.legacyOrchestrationConfirmation) { confirmation in
            Button(String(localized: "Cancel"), role: .cancel) { model.cancelLegacyOrchestration() }
            Button(String(localized: "Turn On Full Autonomy")) {
                Task { await model.confirmLegacyOrchestration(confirmation) }
            }
            .accessibilityIdentifier("legacy-orchestration-confirm-submit")
        } message: { _ in
            Text("Routine plans, scheduling, outgoing messages and everyday phone changes run without a confirmation card, and each one is recorded. Physical passwords, sign-ins and two-factor codes, private-space boundaries, locks and security systems, system permissions, clipboard files and details only you know still ask you. The three prompt options turn on with it. Switching back to Guided takes effect at once.")
        }
        .alert(String(localized: "Enable Full access? [Agent Permissions]"),
               isPresented: Binding(get: { model.fullAccessConfirmShown }, set: { if !$0 { model.fullAccessConfirmClosed() } }),
               presenting: model.fullAccessConfirmation) { confirmation in
            Button(String(localized: "Cancel"), role: .cancel) { model.cancelFullAccess() }
            Button(String(localized: "Enable Full access [Agent Permissions]")) {
                Task { await model.confirmFullAccess(confirmation) }
            }
            .accessibilityIdentifier("unified-full-access-confirm-submit")
        } message: { _ in
            Text(AgentPermissionsModel.fullAccessConfirmationMessage)
        }
        .sheet(item: $editingPurpose) { purpose in
            PurposePermissionEditorSheet(purpose: purpose, options: model.modeOptions(for: purpose),
                                         saving: model.savingPurpose) { mode in
                let ok = await model.savePurposePermission(purpose, mode: mode)
                if ok { editingPurpose = nil }
            }
        }
        .sheet(item: $editingRole) { row in
            RolePermissionEditorSheet(row: row, options: model.modeOptions(forRole: row.role),
                                      saving: model.savingRole) { mode in
                let ok = await model.saveRolePermission(id: row.id, mode: mode)
                if ok { editingRole = nil }
            }
        }
    }

    /// Older hubs without a 3+1 policy or unified tier: the single orchestration write lives here.
    private var legacyOrchestrationSection: some View {
        let current = model.legacyOrchestrationPolicy ?? AgentFollowUpText.guidedPolicy
        let shown = AgentFollowUpText.displayedPolicy(current)
        return Section {
            Picker(selection: Binding(get: { shown }, set: { value in
                guard value != current, AgentFollowUpText.orchestrationPolicies.contains(value) else { return }
                Task { await model.chooseLegacyOrchestrationPolicy(value) }
            })) {
                if !AgentFollowUpText.orchestrationPolicies.contains(shown) {
                    Text(PermissionPolicyCopy.customPresetTitle).lineLimit(1).tag(shown)
                }
                ForEach(AgentFollowUpText.orchestrationPolicies, id: \.self) { option in
                    Text(option == AgentFollowUpText.autonomousPolicy ? PermissionPolicyCopy.legacyFullAutonomy : PermissionPolicyCopy.legacyGuided)
                        .lineLimit(1).tag(option)
                }
            } label: {
                Label { Text(PermissionPolicyCopy.legacyOrchestrationTitle).lineLimit(2) } icon: { ThemedIcon(Theme.Icon.supervised) }
            }
            .pickerStyle(.menu)
            .disabled(model.savingLegacyOrchestration)
            .accessibilityIdentifier("permission-policy.legacy-orchestration")
        } header: {
            Text(PermissionPolicyCopy.triggerBlockTitle)
        } footer: {
            Text("Guided confirms each step. Full Autonomy lets routine plans, scheduling, and outgoing messages run without a confirmation card; passwords, sign-ins, and private-space boundaries still ask. [Agent Permissions]")
        }
    }

    private var unifiedPermissionTierSection: some View {
        let current = model.unifiedTier
        let explicit = model.unifiedTierExplicit
        let tiers = model.unifiedTiers
        let currentTitle = AgentPermissionCopy.modeTitle(current.rawValue)
        // Read while drawing, not in the buttons' jobs: those can start after a refresh brought in another assistant.
        let manager = model.assistant?.manager
        return Section {
            if let error = model.error {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Label(error, systemImage: Theme.Icon.error)
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.danger)
                    Button("Reload [Lark Chat Pins View 7bdd5c]") { Task { await model.load(fresh: true) } }
                        .lineLimit(1)
                }
            }
            Text("One global permission level for Agents and Assistant. Read-only tasks, passwords, sign-in forms, physical locks, and guest/inbox isolation always stay protected. [Agent Permissions]")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            if !explicit {
                NoticeBanner(
                    text: String(localized: "Not yet saved to this assistant. Legacy launcher defaults (such as Cursor) may still apply until you save a level. [Agent Permissions]"),
                    tone: .neutral,
                    lineLimit: nil
                ) {
                    Button {
                        Haptics.tap()
                        Task { await model.chooseUnifiedTier(current, for: manager) }
                    } label: {
                        Text("Apply \(currentTitle) [Agent Permissions]").lineLimit(1)
                    }
                    .disabled(model.savingTier)
                    .accessibilityIdentifier("unified-permission-tier-apply-default")
                }
                .accessibilityIdentifier("unified-permission-tier-unpersisted")
            }
            ForEach(tiers) { option in
                let chosen = current == option
                Button {
                    Haptics.tap()
                    Task { await model.chooseUnifiedTier(option, for: manager) }
                } label: {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(chosen ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                            .foregroundStyle(chosen ? Theme.accent : .secondary)
                            .font(Theme.Font.bodyStrong)
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(AgentPermissionCopy.modeTitle(option.rawValue))
                                .font(Theme.Font.bodyStrong)
                                .foregroundStyle(.primary)
                            Text(AgentPermissionsModel.unifiedTierDetail(option))
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        Spacer(minLength: 0)
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(model.savingTier)
                .accessibilityIdentifier("unified-permission-tier.\(option.rawValue)")
            }
            if current == .bypassPermissions {
                Text("The Agent can edit files and run commands without asking. [Agent Permissions]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.cautionText)
                    .fixedSize(horizontal: false, vertical: true)
            }
        } header: {
            Text("Permission level [Agent Permissions]")
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("unified-permission-tier")
    }

    private func approvalPlainExplainSection(_ on: Bool) -> some View {
        Section {
            SettingsSwitchRow(
                title: String(localized: "AI explanations for approvals [Agent Permissions]"),
                detail: String(localized: "For requests that are hard to summarize, send the tool name and arguments to your Sorting model for an explanation. [Agent Permissions]"),
                symbol: Theme.Icon.info,
                titleLines: 2,
                accessibilityID: "approval-plain-explain",
                isOn: Binding(get: { on }, set: { next in
                    Task { await model.saveApprovalPlainExplain(next) }
                })
            )
            .disabled(model.savingPlainExplain)
        } header: {
            Text("Safety & approvals [Agent Permissions]")
        }
    }

    private func codingDefaultSection(_ coding: ModelPurpose) -> some View {
        let persisted = model.codingEffectiveMode
        let saved = model.codingSavedMode
        let selected = codingDraft ?? persisted
        let options = model.codingModeOptions
        let available = Set(options.map(\.id))
        return Section {
            Text("Applies to Agents you start and writable tasks Persona dispatches. A dispatch role can be set as an exception. [Agent Permissions]")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            ForEach(AgentPermissionCopy.commonModes, id: \.self) { mode in
                let enabled = available.contains(mode)
                let chosen = selected == mode
                Button {
                    guard enabled else { return }
                    Haptics.tap()
                    codingDraft = mode
                } label: {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(chosen ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                            .foregroundStyle(chosen ? Theme.accent : .secondary)
                            .font(Theme.Font.bodyStrong)
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(AgentPermissionCopy.modeTitle(mode))
                                .font(Theme.Font.bodyStrong)
                                .foregroundStyle(.primary)
                            Text(AgentPermissionCopy.modeDetail(mode))
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        Spacer(minLength: 0)
                    }
                    .opacity(enabled ? 1 : 0.5)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(!enabled || model.savingCoding)
                .accessibilityIdentifier("agent-default-permission.\(mode)")
            }
            if !selected.isEmpty, !AgentPermissionCopy.commonModes.contains(selected) {
                let currentTitle = AgentPermissionCopy.modeTitle(selected)
                Text("Currently using \(currentTitle). [Agent Permissions]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            }
            if codingDraft == "bypassPermissions", persisted != "bypassPermissions" {
                Text("The Agent can edit files and run commands without asking. [Agent Permissions]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.cautionText)
                    .fixedSize(horizontal: false, vertical: true)
            }
            HStack(spacing: Theme.Space.s) {
                if saved.isEmpty, let source = coding.effectivePermission?.sourceLabel, !source.isEmpty {
                    Text("Currently from \(source) [Agent Permissions]")
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
                Spacer(minLength: 0)
                Button {
                    editingPurpose = coding
                } label: {
                    Text("More modes [Agent Permissions]").lineLimit(1)
                }
                .themedButton()
                .disabled(model.savingCoding)
                Button {
                    guard let draft = codingDraft else { return }
                    Task {
                        if await model.saveCodingDefault(draft) {
                            codingDraft = nil
                        }
                    }
                } label: {
                    Text("Save").lineLimit(1)
                }
                .themedButton(prominent: true)
                .disabled(model.savingCoding || codingDraft == nil || codingDraft == saved)
                .accessibilityIdentifier("agent-default-permission.save")
            }
        } header: {
            Text("Agent default permission [Agent Permissions]")
        } footer: {
            Text("Tasks with Persona’s read-only protection can only read. [Agent Permissions]")
        }
    }

    private func approvalRoutingSection(_ scope: String) -> some View {
        Section {
            Picker(selection: Binding(get: { scope }, set: { next in
                guard next != scope else { return }
                Task { await model.saveApprovalRouting(next) }
            })) {
                ForEach(model.approvalRoutingChoices, id: \.self) { id in
                    Text(AgentPermissionsModel.routingTitle(id)).lineLimit(2).tag(id)
                }
            } label: {
                Text(scope == "off"
                     ? String(localized: "Ask me directly [Agent Permissions]")
                     : String(localized: "Supervisor first [Agent Permissions]"))
                    .lineLimit(1)
            }
            .pickerStyle(.menu)
            .disabled(model.savingRouting)
            .accessibilityIdentifier("agent-approval-routing")
            let hint = AgentPermissionsModel.routingHint(scope)
            if !hint.isEmpty {
                Text(hint)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        } header: {
            Text("Who handles requests for confirmation? [Agent Permissions]")
        } footer: {
            Text("Actions requiring your personal approval still come to you. [Agent Permissions]")
        }
    }

    private var rolePermissionsSection: some View {
        let defaultMode = model.codingEffectiveMode
        return Section {
            ForEach(model.workerRoleRows) { row in
                let modeLabel: String = {
                    if row.role.readonly { return String(localized: "Read-only") }
                    if !row.currentMode.isEmpty { return AgentPermissionCopy.modeTitle(row.currentMode) }
                    if !defaultMode.isEmpty {
                        let defTitle = AgentPermissionCopy.modeTitle(defaultMode)
                        return String(localized: "Follows default · \(defTitle) [Agent Permissions]")
                    }
                    return String(localized: "Follow the Agent default permission [Agent Permissions]")
                }()
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Button {
                        guard !row.role.readonly else { return }
                        editingRole = row
                    } label: {
                        HStack(spacing: Theme.Space.s) {
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(row.role.displayName.isEmpty ? row.id : row.role.displayName)
                                    .font(Theme.Font.body)
                                    .foregroundStyle(.primary)
                                if row.isDefault {
                                    Text("Default [Collaboration Roles]")
                                        .font(Theme.Font.label)
                                        .foregroundStyle(.secondary)
                                }
                            }
                            Spacer(minLength: 0)
                            if row.isException {
                                Chip(text: String(localized: "Exception [Agent Permissions]"),
                                     look: row.isStricter ? .review(.caution) : .outline,
                                     compact: true)
                            }
                            Text(modeLabel)
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                                .lineLimit(2)
                        }
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .disabled(row.role.readonly || model.savingRole)
                    if row.isStricter {
                        HStack(spacing: Theme.Space.s) {
                            Text("Stricter than the default [Agent Permissions]")
                                .font(Theme.Font.label)
                                .foregroundStyle(Theme.cautionText)
                            Spacer(minLength: 0)
                            Button {
                                Task { _ = await model.saveRolePermission(id: row.id, mode: nil) }
                            } label: {
                                Text("Follow default [Agent Permissions]")
                                    .font(Theme.Font.label)
                                    .foregroundStyle(Theme.accent)
                                    .lineLimit(1)
                            }
                            .buttonStyle(.borderless)
                            .disabled(model.savingRole)
                            .accessibilityIdentifier("role-permission.reset.\(row.id)")
                        }
                    }
                }
                .accessibilityIdentifier("role-permission.\(row.id)")
            }
        } header: {
            Text("Dispatch role permissions [Agent Permissions]")
        } footer: {
            Text("Roles without their own setting follow the Agent default permission. [Agent Permissions]")
        }
    }

    private var personaPermissionsSection: some View {
        let globalMode = model.personaDefaultMode
        let summary = globalMode.isEmpty
            ? String(localized: "Not set (defaults to Full access) [Agent Permissions]")
            : AgentPermissionCopy.modeTitle(globalMode)
        return Section {
            DisclosureSection(isExpanded: $personaDefaultExpanded) {
                if globalMode.isEmpty {
                    Text("No Persona default permission is set. New Persona chats, main chat (unless customized), and scheduled tasks currently fall back to Full access without asking. [Agent Permissions]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(Theme.danger)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("persona-default-permission.warning")
                }
                Picker(selection: Binding(get: { globalMode }, set: { value in
                    guard !value.isEmpty, value != globalMode else { return }
                    Task { await model.savePersonaDefault(value) }
                })) {
                    if globalMode.isEmpty {
                        Text("Not set (defaults to Full access) [Agent Permissions]").tag("")
                    }
                    ForEach(SessionModes.listed(SessionModes.assistantModes, current: globalMode.isEmpty ? nil : globalMode)) { option in
                        Text(AgentPermissionCopy.modeTitle(option.id)).lineLimit(1).tag(option.id)
                    }
                } label: {
                    Text("Persona default permission [Agent Permissions]").lineLimit(2)
                }
                .pickerStyle(.menu)
                .disabled(model.savingPersonaDefault)
                .accessibilityIdentifier("default-permission-mode")
            } label: {
                HStack(spacing: Theme.Space.s) {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text("Persona default permission [Agent Permissions]")
                            .font(Theme.Font.body)
                            .foregroundStyle(.primary)
                        Text("Used by Persona chats, the background supervisor and scheduled tasks without a rule of their own. [Agent Permissions]")
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    Spacer(minLength: 0)
                    Text(summary)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(globalMode.isEmpty ? Theme.danger : .secondary)
                        .lineLimit(1)
                }
            }
            ForEach(model.personaPurposes) { purpose in
                let ep = purpose.effectivePermission
                let mode = ep?.mode ?? ModelConfigurationModel.permissionModeInEffect(purpose) ?? ""
                let label = mode.isEmpty ? (ep?.sourceLabel ?? String(localized: "Follow default [Model Profiles]")) : AgentPermissionCopy.modeTitle(mode)
                Button {
                    editingPurpose = purpose
                } label: {
                    HStack(spacing: Theme.Space.s) {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(purpose.name)
                                .font(Theme.Font.body)
                                .foregroundStyle(.primary)
                            if let source = ep?.sourceLabel, !source.isEmpty, source != label {
                                Text(source)
                                    .font(Theme.Font.label)
                                    .foregroundStyle(ep?.implicitBypass == true ? Theme.danger : .secondary)
                            }
                        }
                        Spacer(minLength: 0)
                        Text(label)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(mode == "bypassPermissions" ? Theme.danger : .secondary)
                            .lineLimit(1)
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
            }
        } header: {
            Text("Persona’s own permissions [Agent Permissions]")
        } footer: {
            Text("What Persona’s chats, supervisor, scheduled tasks and features may do without asking. This does not affect the Agent default permission above. [Agent Permissions]")
        }
    }
}

/// The permission editor sheets' way out (#36132): the shared ✕ at the leading corner. With a changed choice it asks
/// before dropping it, as `sheetCancel` does on a Mac, and the sheet can't be swiped away meanwhile; Save stays as is.
private struct PermissionEditorClose: ViewModifier {
    var unsaved: Bool
    var saving: Bool
    @Environment(\.dismiss) private var dismiss
    @State private var asking = false

    func body(content: Content) -> some View {
        content
            .toolbar {
                SheetClose(disabled: saving) {
                    if unsaved { asking = true } else { dismiss() }
                }
            }
            .interactiveDismissDisabled(unsaved || saving)
            .accessibleConfirmationDialog("Discard Unsaved Changes?", isPresented: $asking, titleVisibility: .visible, hasCancel: true) {
                Button("Discard Changes", role: .destructive) { dismiss() }
                Button("Keep Editing", role: .cancel) {}
            } message: {
                Text("If you close it, the changes you made won't be saved.")
            }
    }
}

private extension View {
    func permissionEditorClose(unsaved: Bool, saving: Bool) -> some View {
        modifier(PermissionEditorClose(unsaved: unsaved, saving: saving))
    }
}

private struct PurposePermissionEditorSheet: View {
    var purpose: ModelPurpose
    var options: [SessionModes.Option]
    var saving: Bool
    var onSave: (String?) async -> Void
    @State private var draft = ""
    @State private var initialized = false

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Picker(String(localized: "Tool permissions [Agent Permissions]"), selection: $draft) {
                        Text("Follow default [Model Profiles]").tag("")
                        ForEach(options) { option in
                            Text(AgentPermissionCopy.modeTitle(option.id)).tag(option.id)
                        }
                    }
                    if draft == "bypassPermissions" {
                        Text("The Agent can edit files and run commands without asking. [Agent Permissions]")
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.danger)
                    }
                }
            }
            .navigationTitle(purpose.name)
            .navigationBarTitleDisplayMode(.inline)
            .permissionEditorClose(unsaved: initialized && draft != (purpose.override.permissionMode ?? ""), saving: saving)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Save") {
                        Task { await onSave(draft.isEmpty ? nil : draft) }
                    }
                    .disabled(saving)
                }
            }
        }
        .onAppear {
            guard !initialized else { return }
            draft = purpose.override.permissionMode ?? ""
            initialized = true
        }
    }
}

private struct RolePermissionEditorSheet: View {
    var row: AgentPermissionsModel.WorkerRoleRow
    var options: [SessionModes.Option]
    var saving: Bool
    var onSave: (String?) async -> Void
    @State private var draft = ""
    @State private var initialized = false

    var body: some View {
        let name = row.role.displayName.isEmpty ? row.id : row.role.displayName
        NavigationStack {
            Form {
                Section {
                    Picker(String(localized: "Tool permissions [Agent Permissions]"), selection: $draft) {
                        Text("Follow the Agent default permission [Agent Permissions]").tag("")
                        if !row.currentMode.isEmpty, !options.contains(where: { $0.id == row.currentMode }) {
                            Text(AgentPermissionCopy.modeTitle(row.currentMode)).tag(row.currentMode)
                        }
                        ForEach(options) { option in
                            Text(AgentPermissionCopy.modeTitle(option.id)).tag(option.id)
                        }
                    }
                    Text("Applies to the primary execution configuration. Fallback configurations and running tasks keep their permissions. [Agent Permissions]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                    if draft == "bypassPermissions" {
                        Text("The Agent can edit files and run commands without asking. [Agent Permissions]")
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.cautionText)
                    }
                }
            }
            .navigationTitle(name)
            .navigationBarTitleDisplayMode(.inline)
            .permissionEditorClose(unsaved: initialized && draft != row.currentMode, saving: saving)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Save") {
                        Task { await onSave(draft.isEmpty ? nil : draft) }
                    }
                    .disabled(saving || draft == row.currentMode)
                }
            }
        }
        .onAppear {
            guard !initialized else { return }
            draft = row.currentMode
            initialized = true
        }
    }
}


/// The unified 4-block `3 + 1` Permissions home (RFC #51621, Phase 2): 3 presets, Workspace & Device,
/// Outward & Personal Domains, Credentials & Sovereignty, and Trigger Trust & Automation, plus the
/// hard boundaries and scope notes. Every value shown comes from the server projection or the owner's
/// unsaved draft; nothing is written until Save, and an unsaved draft is clearly marked apart from the
/// saved server state.
struct Permissions3Plus1Section: View {
    var model: AgentPermissionsModel

    var body: some View {
        if let draft = model.draftPolicy {
            statusSection
            if model.policyMigrationNotice != .none { migrationSection }
            presetsSection
            workspaceSection(draft)
            personalSection(draft)
            credentialsSection(draft)
            triggerSection(draft)
            hardBoundariesSection
            scopesSection
            saveSection
        }
    }

    // MARK: Status and migration

    private var statusSection: some View {
        let dirty = model.hasUnsavedPolicyChanges
        let needsConfirmation = model.policyReconciliationPending && !dirty
        let savedTitle = PermissionPolicyCopy.presetTitle(model.savedPreset ?? .custom)
        let statusTitle = dirty ? PermissionPolicyCopy.unsavedChanges
            : (needsConfirmation ? PermissionPolicyCopy.needsConfirmation : PermissionPolicyCopy.savedOnServer)
        return Section {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(dirty || needsConfirmation ? Theme.Icon.info : Theme.Icon.successFilled)
                    .foregroundStyle(dirty || needsConfirmation ? Theme.cautionText : Theme.positive)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(statusTitle)
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(dirty || needsConfirmation ? Theme.cautionText : .primary)
                    Text(PermissionPolicyCopy.savedOnServer + " · " + savedTitle)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Spacer(minLength: 0)
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("permission-policy.status")
            if dirty {
                NoticeBanner(text: PermissionPolicyCopy.unsavedBanner, tone: .caution, lineLimit: nil) { EmptyView() }
                    .accessibilityIdentifier("permission-policy.unsaved-banner")
            }
            if let error = model.error {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Label(error, systemImage: Theme.Icon.error)
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.danger)
                    Button(String(localized: "Reload [Lark Chat Pins View 7bdd5c]")) { Task { await model.load(fresh: true) } }
                        .lineLimit(1)
                        .accessibilityIdentifier("permission-policy.reload")
                }
                .accessibilityIdentifier("permission-policy.refresh-error")
            }
            if let error = model.policyError {
                Label(error, systemImage: Theme.Icon.error)
                    .font(Theme.Font.label)
                    .foregroundStyle(Theme.danger)
                    .accessibilityIdentifier("permission-policy.error")
            }
        } header: {
            Text(PermissionPolicyCopy.permissionsTitle)
        }
    }

    private var migrationSection: some View {
        let notice = model.policyMigrationNotice
        return Section {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Label(PermissionPolicyCopy.migrationTitle(notice), systemImage: Theme.Icon.info)
                    .font(Theme.Font.bodyStrong)
                Text(PermissionPolicyCopy.migrationMessage(notice))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("permission-policy.migration-notice")
        }
    }

    // MARK: Presets

    private var presetsSection: some View {
        let manager = model.assistant?.manager
        return Section {
            ForEach(PermissionPreset.selectable, id: \.rawValue) { preset in
                let chosen = model.draftPreset == preset
                Button {
                    Haptics.tap()
                    model.editing(for: manager)?.selectPreset(preset)
                } label: {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(chosen ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                            .foregroundStyle(chosen ? Theme.accent : .secondary)
                            .font(Theme.Font.bodyStrong)
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            HStack(spacing: Theme.Space.xs) {
                                Text(PermissionPolicyCopy.presetTitle(preset))
                                    .font(Theme.Font.bodyStrong)
                                    .foregroundStyle(.primary)
                                if preset == .developerVelocity {
                                    Chip(text: PermissionPolicyCopy.recommendedBadge, look: .tint(Theme.accent), compact: true)
                                }
                            }
                            Text(PermissionPolicyCopy.presetDetail(preset))
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        Spacer(minLength: 0)
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(model.savingPolicy)
                .accessibilityIdentifier("permission-policy.preset.\(preset.rawValue)")
            }
            Text(PermissionPolicyCopy.presetsDetail)
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        } header: {
            Text(PermissionPolicyCopy.presetsTitle)
        }
    }

    // MARK: Track 1 — Workspace & Device

    private func workspaceSection(_ draft: PermissionPolicy) -> some View {
        let tier = draft.workspace.tier
        let manager = model.assistant?.manager
        return Section {
            Picker(selection: Binding(get: { tier.rawValue }, set: { raw in
                if let next = PermissionWorkspaceTier.all.first(where: { $0.rawValue == raw }) { model.editing(for: manager)?.setWorkspaceTier(next) }
            })) {
                if !PermissionWorkspaceTier.all.contains(tier) {
                    Text(PermissionPolicyCopy.unknownTierTitle).lineLimit(1).tag(tier.rawValue)
                }
                ForEach(PermissionWorkspaceTier.all, id: \.rawValue) { option in
                    Text(PermissionPolicyCopy.workspaceTierTitle(option)).lineLimit(1).tag(option.rawValue)
                }
            } label: {
                Label {
                    Text(PermissionPolicyCopy.workspaceAccessTitle).lineLimit(2)
                } icon: {
                    ThemedIcon(Theme.Icon.permissions)
                }
            }
            .pickerStyle(.menu)
            .disabled(model.savingPolicy)
            .accessibilityIdentifier("permission-policy.workspace.tier")
            Text(PermissionPolicyCopy.workspaceTierDetail(tier))
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            if tier == .fullAccess {
                Toggle(isOn: Binding(get: { draft.workspace.confirmHighRiskChanges }, set: { model.editing(for: manager)?.setConfirmHighRisk($0) })) {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(PermissionPolicyCopy.confirmHighRiskTitle)
                            .font(Theme.Font.body)
                        Text(PermissionPolicyCopy.confirmHighRiskDetail)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .disabled(model.savingPolicy)
                .accessibilityIdentifier("permission-policy.workspace.confirmHighRisk")
                Text(PermissionPolicyCopy.confirmHighRiskFullAccessDetail)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        } header: {
            Text(PermissionPolicyCopy.workspaceBlockTitle)
        } footer: {
            Text(PermissionPolicyCopy.workspaceBlockDetail)
        }
    }

    // MARK: Track 2 — Outward & Personal Domains

    private func personalSection(_ draft: PermissionPolicy) -> some View {
        let manager = model.assistant?.manager
        return Section {
            ForEach(PermissionPersonalDomain.allCases) { domain in
                let current = domain.policy(draft)
                let tier = current.tier
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Picker(selection: Binding(get: { tier.rawValue }, set: { raw in
                        if let next = PermissionPersonalTier.all.first(where: { $0.rawValue == raw }) {
                            model.editing(for: manager)?.setPersonalTier(domain, next)
                        }
                    })) {
                        if !PermissionPersonalTier.all.contains(tier) {
                            Text(PermissionPolicyCopy.unknownTierTitle).lineLimit(1).tag(tier.rawValue)
                        }
                        ForEach(PermissionPersonalTier.all, id: \.rawValue) { option in
                            Text(PermissionPolicyCopy.personalTierTitle(option)).lineLimit(1).tag(option.rawValue)
                        }
                    } label: {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(PermissionPolicyCopy.personalDomainTitle(domain))
                                .font(Theme.Font.body)
                            Text(PermissionPolicyCopy.personalDomainDetail(domain))
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    .pickerStyle(.menu)
                    .disabled(model.savingPolicy)
                    .accessibilityIdentifier("permission-policy.personal.\(domain.rawValue).tier")
                    Text(PermissionPolicyCopy.personalTierDetail(tier))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    if tier == .autoWithinScope {
                        Text(PermissionPolicyCopy.personalScopeSummary(current.scope, domain: domain))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
        } header: {
            Text(PermissionPolicyCopy.personalBlockTitle)
        } footer: {
            Text(PermissionPolicyCopy.personalBlockDetail)
        }
    }

    // MARK: Track 3 — Credentials & Sovereignty

    private func credentialsSection(_ draft: PermissionPolicy) -> some View {
        let manager = model.assistant?.manager
        return Section {
            ForEach(PermissionCredentialDomain.allCases) { domain in
                let current = domain.policy(draft)
                let tier = current.tier
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Picker(selection: Binding(get: { tier.rawValue }, set: { raw in
                        if let next = PermissionCredentialTier.all.first(where: { $0.rawValue == raw }) {
                            model.editing(for: manager)?.setCredentialTier(domain, next)
                        }
                    })) {
                        if !PermissionCredentialTier.all.contains(tier) {
                            Text(PermissionPolicyCopy.unknownTierTitle).lineLimit(1).tag(tier.rawValue)
                        }
                        ForEach(PermissionCredentialTier.all, id: \.rawValue) { option in
                            Text(PermissionPolicyCopy.credentialTierTitle(option)).lineLimit(1).tag(option.rawValue)
                        }
                    } label: {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(PermissionPolicyCopy.credentialDomainTitle(domain))
                                .font(Theme.Font.body)
                            Text(PermissionPolicyCopy.credentialDomainDetail(domain))
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    .pickerStyle(.menu)
                    .disabled(model.savingPolicy)
                    .accessibilityIdentifier("permission-policy.credentials.\(domain.rawValue).tier")
                    Text(PermissionPolicyCopy.credentialTierDetail(tier))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    if tier == .managedVaultAutoFill {
                        Text(PermissionPolicyCopy.vaultTargetsSummary(current.allowedVaultTargets))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
        } header: {
            Text(PermissionPolicyCopy.credentialBlockTitle)
        } footer: {
            Text(PermissionPolicyCopy.credentialBlockDetail)
        }
    }

    // MARK: Axis 1 — Trigger Trust & Automation

    private func triggerSection(_ draft: PermissionPolicy) -> some View {
        let automation = draft.trigger.automationTier
        let external = draft.trigger.externalTier
        let manager = model.assistant?.manager
        return Section {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Picker(selection: Binding(get: { automation.rawValue }, set: { raw in
                    if let next = PermissionAutomationTier.all.first(where: { $0.rawValue == raw }) { model.editing(for: manager)?.setAutomationTier(next) }
                })) {
                    if !PermissionAutomationTier.all.contains(automation) {
                        Text(PermissionPolicyCopy.unknownTierTitle).lineLimit(1).tag(automation.rawValue)
                    }
                    ForEach(PermissionAutomationTier.all, id: \.rawValue) { option in
                        Text(PermissionPolicyCopy.automationTierTitle(option)).lineLimit(1).tag(option.rawValue)
                    }
                } label: {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(PermissionPolicyCopy.automationRulesTitle)
                            .font(Theme.Font.body)
                        Text(PermissionPolicyCopy.automationRulesDetail)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .pickerStyle(.menu)
                .disabled(model.savingPolicy)
                .accessibilityIdentifier("permission-policy.trigger.automation_tier")
                Text(PermissionPolicyCopy.automationTierDetail(automation))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                if automation == .ruleAllowlist {
                    Text(PermissionPolicyCopy.automationRulesSummary(draft.trigger.automationRules))
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Picker(selection: Binding(get: { external.rawValue }, set: { raw in
                    if let next = PermissionExternalTier.all.first(where: { $0.rawValue == raw }) { model.editing(for: manager)?.setExternalTier(next) }
                })) {
                    if !PermissionExternalTier.all.contains(external) {
                        Text(PermissionPolicyCopy.unknownTierTitle).lineLimit(1).tag(external.rawValue)
                    }
                    ForEach(PermissionExternalTier.all, id: \.rawValue) { option in
                        Text(PermissionPolicyCopy.externalTierTitle(option)).lineLimit(1).tag(option.rawValue)
                    }
                } label: {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(PermissionPolicyCopy.externalInputTitle)
                            .font(Theme.Font.body)
                        Text(PermissionPolicyCopy.externalInputDetail)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .pickerStyle(.menu)
                .disabled(model.savingPolicy)
                .accessibilityIdentifier("permission-policy.trigger.external_tier")
                Text(PermissionPolicyCopy.externalTierDetail(external))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                if external == .allowlisted {
                    Text(PermissionPolicyCopy.externalAllowedActionsSummary(draft.trigger.externalAllowedActions))
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        } header: {
            Text(PermissionPolicyCopy.triggerBlockTitle)
        } footer: {
            Text(PermissionPolicyCopy.triggerBlockDetail)
        }
    }

    // MARK: Hard boundaries and scopes

    private var hardBoundariesSection: some View {
        Section {
            ForEach(PermissionPolicyCopy.hardBoundaries, id: \.self) { line in
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.permissions)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                    Text(line)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        } header: {
            Text(PermissionPolicyCopy.hardBoundariesTitle)
        } footer: {
            Text(PermissionPolicyCopy.hardBoundariesDetail)
        }
        .accessibilityIdentifier("permission-policy.hard-boundaries")
    }

    private var scopesSection: some View {
        Section {
            ForEach(PermissionPolicyCopy.scopes) { scope in
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(scope.title)
                        .font(Theme.Font.bodyStrong)
                    Text(scope.detail)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        } header: {
            Text(PermissionPolicyCopy.scopesTitle)
        }
        .accessibilityIdentifier("permission-policy.scopes")
    }

    // MARK: Save and discard

    private var saveSection: some View {
        // Read while drawing, not in the button's job, as for the permission levels.
        let manager = model.assistant?.manager
        return Section {
            HStack(spacing: Theme.Space.s) {
                Spacer(minLength: 0)
                Button(PermissionPolicyCopy.discardChanges) { model.editing(for: manager)?.discardPolicyDraft() }
                    .themedButton()
                    .disabled(!model.hasUnsavedPolicyChanges || model.savingPolicy)
                    .accessibilityIdentifier("permission-policy.discard")
                Button(PermissionPolicyCopy.saveChanges) { Task { _ = await model.savePolicyDraft(for: manager) } }
                    .themedButton(prominent: true)
                    .disabled(!model.policySaveEnabled)
                    .accessibilityIdentifier("permission-policy.save")
            }
        } footer: {
            Text(PermissionPolicyCopy.presetsDetail)
        }
    }
}

/// Read-only Automation view state derived from the server's permission projection. Shown on the
/// Automation & Safety settings page: it never writes a policy of its own and links to the single
/// Permissions home where every write lives.
struct PermissionsAutomationSummarySection: View {
    let state: APIClient.AssistantState?

    var body: some View {
        let summary = PermissionAutomationSummary(projection: state?.permissionPolicy,
                                                  migration: state?.permissionMigration,
                                                  legacyOrchestrationPolicy: state?.orchestrationPolicy)
        Section {
            if let preset = summary.presetTitle {
                summaryRow(title: PermissionPolicyCopy.policyPresetTitle, value: preset,
                           identifier: "settings-v2-policy-preset")
            }
            if let title = summary.automationTierTitle, let detail = summary.automationTierDetail {
                summaryRow(title: PermissionPolicyCopy.automationRulesTitle, value: title, detail: detail,
                           identifier: "settings-v2-automation-tier")
                if let rules = summary.automationRulesSummary {
                    Text(rules)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            if let title = summary.externalTierTitle, let detail = summary.externalTierDetail {
                summaryRow(title: PermissionPolicyCopy.externalInputTitle, value: title, detail: detail,
                           identifier: "settings-v2-external-tier")
                if let actions = summary.externalAllowedActionsSummary {
                    Text(actions)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            if let legacy = summary.legacyOrchestrationLabel {
                summaryRow(title: PermissionPolicyCopy.legacyOrchestrationTitle, value: legacy,
                           identifier: "settings-v2-legacy-orchestration")
            }
            NavigationLink { DefaultPermissionsView() } label: {
                Label(String(localized: "Open Permissions [Agent Permissions]"), systemImage: Theme.Icon.permissions)
                    .lineLimit(2)
            }
            .accessibilityIdentifier("settings-v2-automation-open-permissions")
        } header: {
            Text(PermissionPolicyCopy.automationSummaryTitle)
        } footer: {
            Text(PermissionPolicyCopy.automationSummaryDetail)
        }
        .accessibilityIdentifier("settings-v2-automation-summary")
    }

    private func summaryRow(title: String, value: String, detail: String? = nil, identifier: String) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Text(title)
                    .font(Theme.Font.body)
                Spacer(minLength: 0)
                Text(value)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.trailing)
                    .lineLimit(2)
            }
            if let detail {
                Text(detail)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier(identifier)
    }
}
