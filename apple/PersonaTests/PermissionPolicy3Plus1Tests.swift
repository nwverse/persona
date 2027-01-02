import SwiftUI
import UIKit
import XCTest
import PersonaWire
@testable import Persona

/// RFC #51621 Phase 2 Apple convergence (PERM-04..08): 3+1 wire decoding and round-trip, legacy mixed-state
/// migration parity, unsaved-vs-saved state, and the read-only derived Automation view.
@MainActor
final class PermissionPolicy3Plus1Tests: XCTestCase {
    private let permissionsFeature = AgentPermissionsModel.modelRolesFeature

    // MARK: Helpers

    private func projectionObject(_ preset: PermissionPreset, _ policy: PermissionPolicy) throws -> Any {
        try JSONSerialization.jsonObject(with: JSONEncoder().encode(PermissionPolicyProjection(preset: preset, policy: policy)))
    }

    private func assistantJSON(policy: PermissionPolicy, preset: PermissionPreset,
                               migration: PermissionMigrationView = PermissionMigrationView(source: .explicitPolicy, legacyMixed: false, reconciliationRequired: false),
                               extra: [String: Any] = [:]) throws -> Data {
        var object: [String: Any] = [
            "machine_id": "m1", "launcher": "claude", "cwd": "/a", "conversations": [], "manager": "assistant",
            "permission_tier": "default", "permission_tier_explicit": true,
            "permission_tiers": ["default", "acceptEdits", "auto", "bypassPermissions"],
        ]
        object["permission_policy"] = try projectionObject(preset, policy)
        object["permission_migration"] = try JSONSerialization.jsonObject(with: JSONEncoder().encode(migration))
        for (key, value) in extra { object[key] = value }
        return try JSONSerialization.data(withJSONObject: object)
    }

    private final class Recorder {
        var saved: [APIClient.AssistantState] = []
        var toasts: [Toast] = []
    }

    private func makeModel(_ hub: FakeHub, _ recorder: Recorder) -> AgentPermissionsModel {
        AgentPermissionsModel(deps: .init(
            api: { hub.client },
            hubFeatures: { [self.permissionsFeature] },
            heldAssistant: { nil },
            savedAssistant: { recorder.saved.append($0) },
            toast: { recorder.toasts.append($0) }
        ))
    }

    // MARK: 1. Wire decoding and round-trip

    func testAssistantAndModelConfigDecode3Plus1WireAndWriteBodiesRoundTrip() throws {
        var policy = PermissionPolicy.preset(.developerVelocity)!
        policy.trigger.automationRules = [PermissionAutomationRule(id: "alerts", source: "schedule",
                                                                  allowedActions: ["notify"], targetAllowlist: ["ops-room"])]
        policy.trigger.externalAllowedActions = ["read"]
        policy.personal.moneySpending = PermissionPersonalDomainPolicy(
            tier: .autoWithinScope,
            scope: PermissionScopeLimits(perTransactionCapCents: 2500, dailyCapCents: 10000,
                                         allowedMerchants: ["shop.example"], allowedChannels: ["web"],
                                         allowedRecipients: ["me@example.com"]))
        policy.credentials.passwordsLogin = PermissionCredentialDomainPolicy(
            tier: .managedVaultAutoFill, allowedVaultTargets: ["vault://login/example"])
        let migration = PermissionMigrationView(source: .legacyMixed, legacyMixed: true, reconciliationRequired: true,
                                                reasons: ["legacy workspace fields disagree"],
                                                warnings: ["bypassPermissions without autonomous orchestration"])
        let data = try assistantJSON(policy: policy, preset: .custom, migration: migration)

        let state = try JSON.decoder.decode(APIClient.AssistantState.self, from: data)
        let decoded = try XCTUnwrap(state.permissionPolicy)
        XCTAssertEqual(decoded.preset, .custom)
        XCTAssertEqual(decoded.policy, policy)
        XCTAssertEqual(state.permissionMigration, migration)
        XCTAssertEqual(decoded.policy.trigger.automationRules?.first?.id, "alerts")
        XCTAssertEqual(decoded.policy.personal.moneySpending.scope.perTransactionCapCents, 2500)
        XCTAssertEqual(decoded.policy.credentials.passwordsLogin.allowedVaultTargets, ["vault://login/example"])

        // Encoding the decoded projection round-trips without losing any field.
        let encodedProjection = try JSONEncoder().encode(decoded)
        let redecoded = try JSONDecoder().decode(PermissionPolicyProjection.self, from: encodedProjection)
        XCTAssertEqual(redecoded, decoded)

        // /model-config carries the same projection and migration view.
        let configData = try JSONSerialization.data(withJSONObject: [
            "purposes": [], "providers": [],
            "permission_policy": try projectionObject(.custom, policy),
            "permission_migration": try JSONSerialization.jsonObject(with: JSONEncoder().encode(migration)),
            "permission_tier_migration_hint": "Review the current permission level.",
        ])
        let config = try JSON.decoder.decode(ModelConfiguration.self, from: configData)
        XCTAssertEqual(config.permissionPolicy?.policy, policy)
        XCTAssertEqual(config.permissionMigration, migration)

        // A preset write names only the preset.
        var presetBody = APIClient.AssistantConfigBody()
        presetBody.permissionPolicy = .preset(.fullCustody)
        let presetObject = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(presetBody)) as? [String: Any])
        XCTAssertEqual(Set(presetObject.keys), ["permission_policy"])
        XCTAssertEqual((presetObject["permission_policy"] as? [String: Any])?["preset"] as? String, "full_custody")
        XCTAssertNil(presetObject["confirm_autonomous"])

        // A block write carries the complete document and never a preset.
        var policyBody = APIClient.AssistantConfigBody()
        policyBody.permissionPolicy = .policy(policy)
        policyBody.confirmAutonomous = true
        let policyObject = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(policyBody)) as? [String: Any])
        let written = try XCTUnwrap(policyObject["permission_policy"] as? [String: Any])
        XCTAssertEqual(Set(written.keys), ["trigger", "workspace", "personal", "credentials"])
        XCTAssertNil(written["preset"])
        XCTAssertEqual(policyObject["confirm_autonomous"] as? Bool, true)
        let writtenPolicy = try JSONDecoder().decode(PermissionPolicy.self, from: JSONSerialization.data(withJSONObject: written))
        XCTAssertEqual(writtenPolicy, policy)

        // A malformed projection from a newer or broken hub never drops the rest of the assistant state.
        let broken = try JSONSerialization.data(withJSONObject: [
            "machine_id": "m1", "launcher": "claude", "cwd": "/a", "conversations": [], "manager": "assistant",
            "permission_tier": "auto", "permission_policy": ["preset": 123],
        ])
        let partial = try JSON.decoder.decode(APIClient.AssistantState.self, from: broken)
        XCTAssertNil(partial.permissionPolicy)
        XCTAssertEqual(partial.permissionTier, "auto")
    }

    // MARK: 2. Legacy mixed-state migration parity

    func testLegacyMixedMigrationParityAndPlainLanguageNotice() async throws {
        // Server projection for legacy default_permission_mode=bypassPermissions with orchestration_policy=guided:
        // the conflicting full-access claim is clamped to ask_every_time, nothing is widened.
        var expected = PermissionPolicy.preset(.strictControl)!
        expected.trigger.automationTier = .draft
        expected.trigger.externalTier = .readOnlyDraft
        let migration = PermissionMigrationView(
            source: .legacyMixed, legacyMixed: true, reconciliationRequired: true,
            reasons: [
                "default_permission_mode bypassPermissions conflicts with non-autonomous orchestration; workspace clamped to ask_every_time",
                "workspace tier ask_every_time mapped from legacy settings",
            ],
            warnings: [
                "bypassPermissions without autonomous orchestration is a legacy mixed state and is not migrated as full access",
                "legacy autonomous orchestration is not silently promoted to full delegation",
            ])
        let data = try assistantJSON(policy: expected, preset: .custom, migration: migration,
                                     extra: ["default_permission_mode": "bypassPermissions", "orchestration_policy": "guided"])
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: String(decoding: data, as: UTF8.self))
        hub.on("GET", "/api/v1/model-config", json: #"{"purposes":[],"providers":[],"default_permission_mode":"bypassPermissions"}"#)
        let recorder = Recorder()
        let model = makeModel(hub, recorder)
        await model.load()

        XCTAssertTrue(model.policySupported)
        XCTAssertEqual(model.savedPolicy, expected)
        XCTAssertEqual(model.draftPolicy, expected)
        XCTAssertFalse(model.hasUnsavedPolicyChanges)
        XCTAssertEqual(model.policyMigrationNotice, .legacyMixed)

        // The owner sees plain language, never the raw server diagnostics with legacy field names.
        let shown = PermissionPolicyCopy.migrationTitle(model.policyMigrationNotice) + " " +
            PermissionPolicyCopy.migrationMessage(model.policyMigrationNotice)
        for raw in ["permission_tier", "default_permission_mode", "orchestration_policy", "bypassPermissions", "model_led", "workspace"] {
            XCTAssertFalse(shown.contains(raw), "migration notice leaked raw token \(raw): \(shown)")
        }
        XCTAssertFalse(PermissionPolicyCopy.migrationMessage(.legacyMixed).isEmpty)

        // Notice classification matches the server source.
        XCTAssertEqual(PermissionPolicyCopy.migrationNotice(migration), .legacyMixed)
        XCTAssertEqual(PermissionPolicyCopy.migrationNotice(PermissionMigrationView(source: .invalidStoredPolicy, legacyMixed: false, reconciliationRequired: true)), .invalidStoredPolicy)
        XCTAssertEqual(PermissionPolicyCopy.migrationNotice(PermissionMigrationView(source: .legacyMigration, legacyMixed: false, reconciliationRequired: true)), .reconciliationRequired)
        XCTAssertEqual(PermissionPolicyCopy.migrationNotice(PermissionMigrationView(source: .explicitPolicy, legacyMixed: false, reconciliationRequired: false)), .none)
        XCTAssertEqual(PermissionPolicyCopy.migrationNotice(nil), .none)

        // An older hub without a 3+1 projection keeps its existing path.
        let legacyHub = FakeHub()
        legacyHub.on("GET", "/api/v1/assistant", json: #"""
        {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
         "permission_tier":"auto","default_permission_mode":"auto","orchestration_policy":"guided"}
        """#)
        legacyHub.on("GET", "/api/v1/model-config", json: #"{"purposes":[],"providers":[],"permission_tier":"auto"}"#)
        let legacy = makeModel(legacyHub, recorder)
        await legacy.load()
        XCTAssertFalse(legacy.policySupported)
        XCTAssertTrue(legacy.unifiedTierSupported)
        XCTAssertEqual(legacy.unifiedTier, .auto)
    }

    // MARK: 3. Unsaved selections vs saved server state

    func testUnsavedSelectionStaysLocalAndSavingWritesPresetOrFullPolicy() async throws {
        let developer = PermissionPolicy.preset(.developerVelocity)!
        let strict = PermissionPolicy.preset(.strictControl)!
        var serverPolicy = developer
        var serverPreset: PermissionPreset = .developerVelocity
        var rejectUnconfirmedEscalation = false
        var putBodies: [[String: Any]] = []

        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant") { _ in
            try self.assistantJSON(policy: serverPolicy, preset: serverPreset)
        }
        hub.on("GET", "/api/v1/model-config") { _ in
            let projection = try self.projectionObject(serverPreset, serverPolicy)
            return try JSONSerialization.data(withJSONObject: [
                "purposes": [], "providers": [], "permission_policy": projection,
                "permission_migration": ["source": "explicit_policy", "legacy_mixed": false, "reconciliation_required": false],
            ])
        }
        hub.on("PUT", "/api/v1/assistant") { req in
            let body = try XCTUnwrap(JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Any])
            putBodies.append(body)
            let rawPolicy = try XCTUnwrap(body["permission_policy"])
            let next: PermissionPolicy
            let nextPreset: PermissionPreset
            if let dict = rawPolicy as? [String: Any], let rawPreset = dict["preset"] as? String {
                let preset = try XCTUnwrap(PermissionPreset.selectable.first { $0.rawValue == rawPreset })
                next = try XCTUnwrap(PermissionPolicy.preset(preset))
                nextPreset = preset
            } else {
                let raw = try JSONSerialization.data(withJSONObject: rawPolicy)
                next = try JSONDecoder().decode(PermissionPolicy.self, from: raw)
                nextPreset = PermissionPreset.selectable.first { PermissionPolicy.preset($0) == next } ?? .custom
            }
            if rejectUnconfirmedEscalation && body["confirm_autonomous"] as? Bool != true {
                throw APIError(status: 400, message: "confirmation required",
                               fields: ["code": "permission_policy_confirmation_required"])
            }
            serverPolicy = next
            serverPreset = nextPreset
            return try self.assistantJSON(policy: next, preset: nextPreset)
        }

        let recorder = Recorder()
        let model = makeModel(hub, recorder)
        await model.load()

        XCTAssertTrue(model.policySupported)
        XCTAssertEqual(model.savedPreset, .developerVelocity)
        XCTAssertEqual(model.draftPolicy, developer)
        XCTAssertEqual(model.draftPreset, .developerVelocity)
        XCTAssertFalse(model.hasUnsavedPolicyChanges)
        XCTAssertFalse(model.policySaveEnabled)
        XCTAssertEqual(model.policyMigrationNotice, .none)

        // Choosing a preset only changes the draft: the saved state and server stay untouched.
        model.selectPreset(.strictControl)
        XCTAssertEqual(model.draftPolicy, strict)
        XCTAssertEqual(model.draftPreset, .strictControl)
        XCTAssertEqual(model.savedPolicy, developer)
        XCTAssertEqual(model.savedPreset, .developerVelocity)
        XCTAssertTrue(model.hasUnsavedPolicyChanges)
        XCTAssertTrue(model.policySaveEnabled)
        XCTAssertTrue(hub.sent("PUT", "/api/v1/assistant").isEmpty)

        // Discard restores the saved server state.
        model.discardPolicyDraft()
        XCTAssertEqual(model.draftPolicy, developer)
        XCTAssertEqual(model.draftPreset, .developerVelocity)
        XCTAssertFalse(model.hasUnsavedPolicyChanges)

        // Saving a preset writes only {"preset": "strict_control"} without confirmation.
        model.selectPreset(.strictControl)
        let presetSaved = await model.savePolicyDraft()
        XCTAssertTrue(presetSaved)
        let presetBody = try XCTUnwrap(putBodies.last)
        XCTAssertEqual((presetBody["permission_policy"] as? [String: Any])?["preset"] as? String, "strict_control")
        XCTAssertNil(presetBody["confirm_autonomous"])
        XCTAssertEqual(model.savedPreset, .strictControl)
        XCTAssertEqual(model.savedPolicy, strict)
        XCTAssertEqual(model.draftPolicy, strict)
        XCTAssertFalse(model.hasUnsavedPolicyChanges)
        XCTAssertEqual(recorder.saved.last?.permissionPolicy?.preset, .strictControl)

        // Editing a block turns the draft into a custom policy without writing yet.
        model.setWorkspaceTier(.fullAccess)
        XCTAssertNil(model.draftPreset)
        XCTAssertEqual(model.draftPolicy?.workspace.tier, .fullAccess)
        XCTAssertEqual(model.savedPolicy?.workspace.tier, .askEveryTime)
        XCTAssertTrue(model.hasUnsavedPolicyChanges)
        let putsBefore = hub.sent("PUT", "/api/v1/assistant").count
        XCTAssertEqual(putsBefore, 1)

        // An escalation is refused by the server until the owner confirms; the unsaved draft survives.
        rejectUnconfirmedEscalation = true
        let unconfirmed = await model.savePolicyDraft()
        XCTAssertFalse(unconfirmed)
        XCTAssertTrue(model.policyConfirmShown)
        let pending = try XCTUnwrap(model.policyConfirmation)
        XCTAssertEqual(model.savedPolicy, strict, "a refused escalation never changes saved state")
        XCTAssertEqual(model.draftPolicy?.workspace.tier, .fullAccess, "the draft is kept for confirmation")
        XCTAssertTrue(model.hasUnsavedPolicyChanges)
        let unconfirmedBody = try XCTUnwrap(putBodies.last)
        let written = try XCTUnwrap(unconfirmedBody["permission_policy"] as? [String: Any])
        XCTAssertEqual(Set(written.keys), ["trigger", "workspace", "personal", "credentials"])
        XCTAssertNil(written["preset"])
        XCTAssertNil(unconfirmedBody["confirm_autonomous"])

        // Confirming resends the same full document with confirm_autonomous: true.
        await model.confirmPolicyEscalation(pending)
        let confirmedBody = try XCTUnwrap(putBodies.last)
        XCTAssertEqual(confirmedBody["confirm_autonomous"] as? Bool, true)
        let confirmedKeys = Set(((confirmedBody["permission_policy"] as? [String: Any]) ?? [:]).keys)
        XCTAssertEqual(confirmedKeys, ["trigger", "workspace", "personal", "credentials"])
        XCTAssertEqual(model.savedPolicy?.workspace.tier, .fullAccess)
        XCTAssertEqual(model.savedPreset, .custom)
        XCTAssertFalse(model.hasUnsavedPolicyChanges)
        XCTAssertFalse(model.policyConfirmShown)
        XCTAssertNil(model.policyConfirmation)

        // High-risk confirmation may be off only under Full access; moving away restores it.
        model.setConfirmHighRisk(false)
        XCTAssertEqual(model.draftPolicy?.workspace.confirmHighRiskChanges, false)
        model.setWorkspaceTier(.autoEdit)
        XCTAssertEqual(model.draftPolicy?.workspace.confirmHighRiskChanges, true)
        XCTAssertEqual(model.draftPolicy?.workspace.tier, .autoEdit)
    }

    // MARK: 4. Read-only derived Automation view

    func testAutomationSummaryDerivesReadOnlyStateFromPolicyAndLegacyFallback() async throws {
        var policy = PermissionPolicy.preset(.developerVelocity)!
        policy.trigger.automationTier = .ruleAllowlist
        policy.trigger.automationRules = [
            PermissionAutomationRule(id: "a", source: "schedule", allowedActions: ["notify"], targetAllowlist: ["ops"]),
            PermissionAutomationRule(id: "b", source: "webhook", allowedActions: ["read"]),
        ]
        policy.trigger.externalTier = .allowlisted
        policy.trigger.externalAllowedActions = ["read", "draft"]
        let migration = PermissionMigrationView(source: .explicitPolicy, legacyMixed: false, reconciliationRequired: false)
        let projection = PermissionPolicyProjection(preset: .custom, policy: policy)
        let summary = PermissionAutomationSummary(projection: projection, migration: migration, legacyOrchestrationPolicy: nil)

        XCTAssertTrue(summary.isReadOnly)
        XCTAssertTrue(summary.hasPolicy)
        XCTAssertEqual(summary.source, .policy(preset: .custom))
        XCTAssertEqual(summary.presetTitle, PermissionPolicyCopy.presetTitle(.custom))
        XCTAssertEqual(summary.automationTier, .ruleAllowlist)
        XCTAssertEqual(summary.automationTierTitle, PermissionPolicyCopy.automationTierTitle(.ruleAllowlist))
        XCTAssertEqual(summary.automationTierDetail, PermissionPolicyCopy.automationTierDetail(.ruleAllowlist))
        XCTAssertEqual(summary.automationRulesSummary, PermissionPolicyCopy.automationRulesSummary(policy.trigger.automationRules))
        XCTAssertEqual(summary.externalTier, .allowlisted)
        XCTAssertEqual(summary.externalTierTitle, PermissionPolicyCopy.externalTierTitle(.allowlisted))
        XCTAssertEqual(summary.externalAllowedActionsSummary, PermissionPolicyCopy.externalAllowedActionsSummary(["read", "draft"]))
        XCTAssertNil(summary.legacyOrchestrationLabel)

        // Legacy fallback keeps plain words: a retired internal value never reaches the screen.
        let legacy = PermissionAutomationSummary(projection: nil, migration: nil, legacyOrchestrationPolicy: "model_led")
        XCTAssertTrue(legacy.isReadOnly)
        XCTAssertFalse(legacy.hasPolicy)
        XCTAssertEqual(legacy.source, .legacyOrchestration("model_led"))
        XCTAssertEqual(legacy.legacyOrchestrationLabel, PermissionPolicyCopy.legacyGuided)
        XCTAssertNil(legacy.automationTierTitle)
        XCTAssertFalse((legacy.legacyOrchestrationLabel ?? "").contains("model_led"))

        let unavailable = PermissionAutomationSummary(projection: nil, migration: nil, legacyOrchestrationPolicy: nil)
        XCTAssertEqual(unavailable.source, .unavailable)
        XCTAssertNil(unavailable.automationTierTitle)

        // Agent Follow-Up refuses orchestration and default-permission writes whenever a 3+1 policy is present,
        // even if no legacy unified tier field came along.
        let hub = FakeHub()
        let data = try assistantJSON(policy: policy, preset: .custom, migration: migration)
        var raw = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        raw.removeValue(forKey: "permission_tier")
        raw.removeValue(forKey: "permission_tier_explicit")
        raw.removeValue(forKey: "permission_tiers")
        raw["orchestration_policy"] = "guided"
        let threePlusOneJSON = String(decoding: try JSONSerialization.data(withJSONObject: raw), as: UTF8.self)
        hub.on("GET", "/api/v1/assistant", json: threePlusOneJSON)
        hub.on("PUT", "/api/v1/assistant", json: threePlusOneJSON)
        let followUp = AgentFollowUpModel(deps: .init(api: { hub.client }, held: { nil }, saved: { _ in }, toast: { _ in }))
        await followUp.load()
        await followUp.chooseOrchestrationPolicy("autonomous")
        await followUp.set(.orchestrationPolicy("autonomous", confirmAutonomous: true))
        await followUp.set(.defaultPermission("bypassPermissions"))
        XCTAssertFalse(followUp.autonomousConfirmShown)
        XCTAssertTrue(hub.sent("PUT", "/api/v1/assistant").isEmpty, "Automation is a read-only derived display")
    }

    // MARK: 4b. Pending reconciliation, cached refresh and modified baseline

    func testPendingReconciliationAllowsSavingUnchangedPolicyAsExplicitDocument() async throws {
        var migrated = PermissionPolicy.preset(.strictControl)!
        migrated.trigger.externalTier = .readOnlyDraft
        var storedMigration = PermissionMigrationView(
            source: .legacyMixed, legacyMixed: true, reconciliationRequired: true,
            reasons: ["legacy workspace fields disagree; the stricter reading wins"],
            warnings: ["bypassPermissions without autonomous orchestration is a legacy mixed state"])
        let explicit = PermissionMigrationView(source: .explicitPolicy, legacyMixed: false, reconciliationRequired: false)
        var putBodies: [[String: Any]] = []
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant") { _ in
            try self.assistantJSON(policy: migrated, preset: .custom, migration: storedMigration)
        }
        hub.on("GET", "/api/v1/model-config") { _ in
            try JSONSerialization.data(withJSONObject: ["purposes": [], "providers": []])
        }
        hub.on("PUT", "/api/v1/assistant") { req in
            let body = try XCTUnwrap(JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Any])
            putBodies.append(body)
            storedMigration = explicit
            return try self.assistantJSON(policy: migrated, preset: .custom, migration: explicit)
        }
        let model = makeModel(hub, Recorder())
        await model.load()

        XCTAssertTrue(model.policySupported)
        XCTAssertFalse(model.hasUnsavedPolicyChanges, "the migrated projection equals the saved draft")
        XCTAssertTrue(model.policyReconciliationPending)
        XCTAssertEqual(model.policyMigrationNotice, .legacyMixed)
        XCTAssertTrue(model.policySaveEnabled, "pending reconciliation can be confirmed without an unrelated edit")

        let saved = await model.savePolicyDraft()
        XCTAssertTrue(saved)
        let body = try XCTUnwrap(putBodies.last)
        let written = try XCTUnwrap(body["permission_policy"] as? [String: Any])
        XCTAssertEqual(Set(written.keys), ["trigger", "workspace", "personal", "credentials"])
        XCTAssertNil(written["preset"], "an unchanged confirmation writes the complete explicit document")
        XCTAssertNil(body["confirm_autonomous"])
        XCTAssertFalse(model.policyReconciliationPending)
        XCTAssertEqual(model.policyMigrationNotice, .none)
        XCTAssertFalse(model.policySaveEnabled)
        XCTAssertFalse(model.hasUnsavedPolicyChanges)

        // Once confirmed, saving again is a no-op.
        let again = await model.savePolicyDraft()
        XCTAssertFalse(again)
        XCTAssertEqual(putBodies.count, 1)
    }

    func testPendingReconciliationWithPresetMatchedLegacyStillWritesExplicitDocument() async throws {
        let developer = PermissionPolicy.preset(.developerVelocity)!
        let legacy = PermissionMigrationView(source: .legacyMigration, legacyMixed: false, reconciliationRequired: true,
                                             reasons: ["workspace full_access preserved only from consistent legacy full-access state"],
                                             warnings: ["legacy autonomous orchestration is not silently promoted to full delegation"])
        let explicit = PermissionMigrationView(source: .explicitPolicy, legacyMixed: false, reconciliationRequired: false)
        var storedMigration = legacy
        var putBodies: [[String: Any]] = []
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant") { _ in
            try self.assistantJSON(policy: developer, preset: .developerVelocity, migration: storedMigration)
        }
        hub.on("GET", "/api/v1/model-config") { _ in
            try JSONSerialization.data(withJSONObject: ["purposes": [], "providers": []])
        }
        hub.on("PUT", "/api/v1/assistant") { req in
            let body = try XCTUnwrap(JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Any])
            putBodies.append(body)
            storedMigration = explicit
            return try self.assistantJSON(policy: developer, preset: .developerVelocity, migration: explicit)
        }
        let model = makeModel(hub, Recorder())
        await model.load()

        XCTAssertEqual(model.policyMigrationNotice, .reconciliationRequired)
        XCTAssertTrue(model.policyReconciliationPending)
        XCTAssertFalse(model.hasUnsavedPolicyChanges)
        XCTAssertTrue(model.policySaveEnabled)

        let saved = await model.savePolicyDraft()
        XCTAssertTrue(saved)
        let body = try XCTUnwrap(putBodies.last)
        let written = try XCTUnwrap(body["permission_policy"] as? [String: Any])
        XCTAssertEqual(Set(written.keys), ["trigger", "workspace", "personal", "credentials"])
        XCTAssertNil(written["preset"])
        XCTAssertFalse(model.policyReconciliationPending)
        XCTAssertEqual(model.policyMigrationNotice, .none)
    }

    func testCachedProjectionSeedsDraftBeforeFailedRefreshAndRetryRecovers() async throws {
        let developer = PermissionPolicy.preset(.developerVelocity)!
        let data = try assistantJSON(policy: developer, preset: .developerVelocity)
        let held = try JSON.decoder.decode(APIClient.AssistantState.self, from: data)
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant") { _ in throw APIError(status: 503, message: "Unavailable") }
        hub.on("GET", "/api/v1/model-config") { _ in throw APIError(status: 503, message: "Unavailable") }
        let recorder = Recorder()
        let model = AgentPermissionsModel(deps: .init(
            api: { hub.client },
            hubFeatures: { [self.permissionsFeature] },
            heldAssistant: { held },
            savedAssistant: { recorder.saved.append($0) },
            toast: { recorder.toasts.append($0) }))
        await model.load()

        XCTAssertTrue(model.policySupported)
        XCTAssertEqual(model.draftPolicy, developer, "the cached projection seeds the draft before any network read")
        XCTAssertEqual(model.draftPreset, .developerVelocity)
        XCTAssertEqual(model.savedPolicy, developer)
        XCTAssertFalse(model.hasUnsavedPolicyChanges)
        XCTAssertNotNil(model.error, "a failed refresh keeps an error and retry path beside the cached policy")
        XCTAssertEqual(model.policyMigrationNotice, .none)

        // Retrying after the hub answers again clears the error and keeps the draft in sync.
        hub.on("GET", "/api/v1/assistant", json: String(decoding: data, as: UTF8.self))
        hub.on("GET", "/api/v1/model-config", json: #"{"purposes":[],"providers":[]}"#)
        await model.load(fresh: true)
        XCTAssertNil(model.error)
        XCTAssertEqual(model.draftPolicy, developer)
        XCTAssertEqual(model.draftPreset, .developerVelocity)
        XCTAssertEqual(model.savedPolicy, developer)
    }

    func testModifiedCategoriesUsesExplicitPolicyEvidenceNotRecommendedPreset() throws {
        let strict = PermissionPolicy.preset(.strictControl)!
        let developer = PermissionPolicy.preset(.developerVelocity)!
        let legacyMigration = PermissionMigrationView(source: .legacyMigration, legacyMixed: false, reconciliationRequired: false)
        let explicit = PermissionMigrationView(source: .explicitPolicy, legacyMixed: false, reconciliationRequired: false)
        func state(policy: PermissionPolicy, preset: PermissionPreset, migration: PermissionMigrationView,
                   extra: [String: Any] = [:]) throws -> APIClient.AssistantState {
            let data = try assistantJSON(policy: policy, preset: preset, migration: migration, extra: extra)
            return try JSON.decoder.decode(APIClient.AssistantState.self, from: data)
        }

        // An untouched legacy profile projects to custom; it must not be marked modified.
        let untouchedLegacy = try state(policy: strict, preset: .custom, migration: legacyMigration,
                                        extra: ["default_permission_mode": "default", "orchestration_policy": "guided"])
        XCTAssertFalse(SettingsV2Registry.modifiedCategories(state: untouchedLegacy).contains(.automation))

        // An explicit recommended preset is the baseline, not a modification; an explicit strict policy is.
        let explicitRecommended = try state(policy: developer, preset: .developerVelocity, migration: explicit)
        XCTAssertFalse(SettingsV2Registry.modifiedCategories(state: explicitRecommended).contains(.automation))
        let explicitStrict = try state(policy: strict, preset: .strictControl, migration: explicit)
        XCTAssertTrue(SettingsV2Registry.modifiedCategories(state: explicitStrict).contains(.automation))

        // Legacy non-default fields still mark Automation modified through the legacy baseline.
        let legacyAutonomous = try state(policy: developer, preset: .developerVelocity, migration: legacyMigration,
                                         extra: ["orchestration_policy": "autonomous", "default_permission_mode": "bypassPermissions"])
        XCTAssertTrue(SettingsV2Registry.modifiedCategories(state: legacyAutonomous).contains(.automation))
    }

    func testCleanLegacyMigrationOffersConfirmationWithoutMarkingModified() async throws {
        let strict = PermissionPolicy.preset(.strictControl)!
        let cleanLegacy = PermissionMigrationView(source: .legacyMigration, legacyMixed: false, reconciliationRequired: false)
        let explicit = PermissionMigrationView(source: .explicitPolicy, legacyMixed: false, reconciliationRequired: false)
        let legacyFields: [String: Any] = ["default_permission_mode": "default", "orchestration_policy": "guided"]
        var storedMigration = cleanLegacy
        var putBodies: [[String: Any]] = []
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant") { _ in
            try self.assistantJSON(policy: strict, preset: .custom, migration: storedMigration, extra: legacyFields)
        }
        hub.on("GET", "/api/v1/model-config") { _ in
            try JSONSerialization.data(withJSONObject: ["purposes": [], "providers": []])
        }
        hub.on("PUT", "/api/v1/assistant") { req in
            let body = try XCTUnwrap(JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Any])
            putBodies.append(body)
            storedMigration = explicit
            return try self.assistantJSON(policy: strict, preset: .custom, migration: explicit, extra: legacyFields)
        }
        let model = makeModel(hub, Recorder())
        await model.load()

        XCTAssertEqual(PermissionPolicyCopy.migrationNotice(cleanLegacy), .reconciliationRequired)
        XCTAssertEqual(model.policyMigrationNotice, .reconciliationRequired)
        XCTAssertTrue(model.policyReconciliationPending)
        XCTAssertFalse(model.hasUnsavedPolicyChanges)
        XCTAssertTrue(model.policySaveEnabled, "a clean legacy migration can be confirmed without an unrelated edit")

        // The untouched legacy profile is still not marked Modified in Settings v2.
        let state = try JSON.decoder.decode(APIClient.AssistantState.self,
            from: try assistantJSON(policy: strict, preset: .custom, migration: cleanLegacy, extra: legacyFields))
        XCTAssertFalse(SettingsV2Registry.modifiedCategories(state: state).contains(.automation))

        let saved = await model.savePolicyDraft()
        XCTAssertTrue(saved)
        let body = try XCTUnwrap(putBodies.last)
        let written = try XCTUnwrap(body["permission_policy"] as? [String: Any])
        XCTAssertEqual(Set(written.keys), ["trigger", "workspace", "personal", "credentials"])
        XCTAssertNil(written["preset"])
        XCTAssertFalse(model.policyReconciliationPending)
        XCTAssertEqual(model.policyMigrationNotice, .none)
        XCTAssertFalse(model.policySaveEnabled)
    }

    func testEditsMadeDuringInFlightRefreshArePreserved() async throws {
        let developer = PermissionPolicy.preset(.developerVelocity)!
        let data = try assistantJSON(policy: developer, preset: .developerVelocity)
        let held = try JSON.decoder.decode(APIClient.AssistantState.self, from: data)
        let hub = FakeHub()
        let started = expectation(description: "refresh started")
        var release: CheckedContinuation<Void, Never>?
        hub.onAsync("GET", "/api/v1/assistant") { _ in
            started.fulfill()
            await withCheckedContinuation { continuation in
                release = continuation
            }
            return data
        }
        hub.on("GET", "/api/v1/model-config", json: #"{"purposes":[],"providers":[]}"#)
        let model = AgentPermissionsModel(deps: .init(
            api: { hub.client },
            hubFeatures: { [self.permissionsFeature] },
            heldAssistant: { held },
            savedAssistant: { _ in },
            toast: { _ in }))
        let refresh = Task { await model.load(fresh: true) }
        await fulfillment(of: [started], timeout: 2)

        // Edit while the refresh is awaiting the server; the retry must not overwrite this draft.
        model.setWorkspaceTier(.askEveryTime)
        XCTAssertEqual(model.draftPolicy?.workspace.tier, .askEveryTime)
        release?.resume()
        release = nil
        await refresh.value

        XCTAssertEqual(model.savedPolicy, developer)
        XCTAssertEqual(model.draftPolicy?.workspace.tier, .askEveryTime,
                       "an edit made while the refresh was in flight survives the server projection")
        XCTAssertTrue(model.hasUnsavedPolicyChanges)
        XCTAssertEqual(model.draftPreset, nil)
    }

    func testPersonalScopeSummaryShowsOnlyEnforcedDimensions() {
        let mixed = PermissionScopeLimits(
            perTransactionCapCents: 2500, dailyCapCents: 10000,
            allowedMerchants: ["shop.example"], allowedChannels: ["web", "chat"],
            allowedRecipients: ["me@example.com"])
        let perTransaction = String(localized: "Per-transaction cap [Agent Permissions]")
        let daily = String(localized: "Daily cap [Agent Permissions]")
        let channels = String(localized: "Allowed channels [Agent Permissions]")
        let merchants = String(localized: "Allowed merchants [Agent Permissions]")

        let money = PermissionPolicyCopy.personalScopeSummary(mixed, domain: .moneySpending)
        XCTAssertTrue(money.contains("shop.example"))
        XCTAssertTrue(money.contains("me@example.com"))
        XCTAssertTrue(money.contains(perTransaction))
        XCTAssertTrue(money.contains(daily))
        XCTAssertTrue(money.contains(merchants))
        XCTAssertFalse(money.contains(channels))
        XCTAssertFalse(money.contains("web, chat"))

        let health = PermissionPolicyCopy.personalScopeSummary(mixed, domain: .healthPrivacy)
        XCTAssertTrue(health.contains("web, chat"))
        XCTAssertTrue(health.contains("me@example.com"))
        XCTAssertTrue(health.contains(channels))
        XCTAssertFalse(health.contains("shop.example"))
        XCTAssertFalse(health.contains(perTransaction))
        XCTAssertFalse(health.contains(daily))
        XCTAssertFalse(health.contains(merchants))

        let speaking = PermissionPolicyCopy.personalScopeSummary(mixed, domain: .speakingAsOwner)
        XCTAssertTrue(speaking.contains("web, chat"))
        XCTAssertTrue(speaking.contains("me@example.com"))
        XCTAssertTrue(speaking.contains(channels))
        XCTAssertFalse(speaking.contains("shop.example"))
        XCTAssertFalse(speaking.contains(perTransaction))
        XCTAssertFalse(speaking.contains(daily))

        // A scope holding only dimensions the evaluator ignores reads as no applicable limits.
        let empty = PermissionPolicyCopy.personalScopeSummary(PermissionScopeLimits(), domain: .moneySpending)
        let moneyIgnoredOnly = PermissionScopeLimits(allowedChannels: ["web"])
        XCTAssertEqual(PermissionPolicyCopy.personalScopeSummary(moneyIgnoredOnly, domain: .moneySpending), empty)
        let channelIgnoredOnly = PermissionScopeLimits(perTransactionCapCents: 2500, allowedMerchants: ["shop.example"])
        XCTAssertEqual(PermissionPolicyCopy.personalScopeSummary(channelIgnoredOnly, domain: .healthPrivacy), empty)
        XCTAssertEqual(PermissionPolicyCopy.personalScopeSummary(channelIgnoredOnly, domain: .speakingAsOwner), empty)
    }

    // MARK: 5. Light and dark rendering evidence (PERSONA_SHOTS=<dir>)

    func testRenderPermissions3Plus1ScreenshotsWhenRequested() async throws {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let isPad = UIDevice.current.userInterfaceIdiom == .pad
        let deviceTag = isPad ? "ipad" : "iphone"
        let langTag = ProcessInfo.processInfo.environment["PERSONA_SHOTS_LANG"] ?? "unknown"
        let size = isPad ? CGSize(width: 834, height: 1194) : CGSize(width: 390, height: 960)

        var policy = PermissionPolicy.preset(.developerVelocity)!
        policy.trigger.automationRules = [
            PermissionAutomationRule(id: "alerts", source: "schedule", allowedActions: ["notify"], targetAllowlist: ["ops"]),
        ]
        let migration = PermissionMigrationView(
            source: .legacyMixed, legacyMixed: true, reconciliationRequired: true,
            reasons: ["legacy workspace fields disagree; the stricter reading wins"],
            warnings: ["bypassPermissions without autonomous orchestration is a legacy mixed state"])
        let hub = FakeHub()
        let data = try assistantJSON(policy: policy, preset: .developerVelocity, migration: migration, extra: [
            "start_requested_tasks": true,
            "task_workspace_preference": "prefer-existing",
            "prompt_runtime_slim": true,
            "prompt_context_dedup": false,
            "prompt_worker_slim": true,
        ])
        let assistantJSONString = String(decoding: data, as: UTF8.self)
        hub.on("GET", "/api/v1/assistant", json: assistantJSONString)
        hub.on("GET", "/api/v1/model-config", json: #"{"purposes":[],"providers":[],"default_permission_mode":"default"}"#)
        let permModel = makeModel(hub, Recorder())
        await permModel.load()
        let assistantState = try JSON.decoder.decode(APIClient.AssistantState.self, from: data)
        let followUp = AgentFollowUpModel(deps: .init(api: { hub.client }, held: { nil }, saved: { _ in }, toast: { _ in }))
        await followUp.load()
        let appModel = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "perm-shots-\(UUID().uuidString)"))
        appModel.forgetRestoredForTests()

        func scrollView(in view: UIView?) -> UIScrollView? {
            guard let view else { return nil }
            if let scroll = view as? UIScrollView { return scroll }
            for child in view.subviews {
                if let found = scrollView(in: child) { return found }
            }
            return nil
        }

        func capture(_ window: UIWindow, name: String) async throws {
            try? await Task.sleep(for: .milliseconds(300))
            let format = UIGraphicsImageRendererFormat()
            format.scale = 1
            format.opaque = true
            let image = UIGraphicsImageRenderer(bounds: window.bounds, format: format).image { _ in
                window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
            }
            try? image.pngData()?.write(to: URL(fileURLWithPath: "\(dir)/\(name).png"))
        }

        func render(_ name: String, title: String, positions: [CGFloat?], @ViewBuilder root: @escaping () -> some View) async throws {
            for scheme: ColorScheme in [.light, .dark] {
                let window = UIWindow(windowScene: scene)
                window.frame = CGRect(origin: .zero, size: size)
                let content = NavigationStack {
                    root()
                        .themedGroupedPage()
                        .navigationTitle(title)
                        .navigationBarTitleDisplayMode(.inline)
                }
                .environment(appModel)
                .environment(\.colorScheme, scheme)
                window.rootViewController = UIHostingController(rootView: content)
                window.overrideUserInterfaceStyle = scheme == .dark ? .dark : .light
                window.backgroundColor = .systemBackground
                window.isHidden = false
                window.layoutIfNeeded()
                try? await Task.sleep(for: .milliseconds(500))
                let schemeTag = scheme == .dark ? "dark" : "light"
                let scroll = scrollView(in: window)
                let topOffset = -(scroll?.adjustedContentInset.top ?? 0)
                for (index, position) in positions.enumerated() {
                    if let position {
                        scroll?.setContentOffset(CGPoint(x: 0, y: topOffset + position), animated: false)
                    } else {
                        // A lazy List grows its content size while cells load: walk to the real bottom.
                        var offset = topOffset
                        for _ in 0..<12 {
                            let maxOffset = max(topOffset, (scroll?.contentSize.height ?? 0) - (scroll?.bounds.height ?? 0) + (scroll?.adjustedContentInset.bottom ?? 0))
                            let next = max(offset, maxOffset)
                            scroll?.setContentOffset(CGPoint(x: 0, y: next), animated: false)
                            try? await Task.sleep(for: .milliseconds(200))
                            let settled = max(topOffset, (scroll?.contentSize.height ?? 0) - (scroll?.bounds.height ?? 0) + (scroll?.adjustedContentInset.bottom ?? 0))
                            if next >= settled - 1 && next == offset { break }
                            offset = next
                        }
                    }
                    try await capture(window, name: "ios-\(name)-\(langTag)-\(deviceTag)-\(schemeTag)-\(index)")
                }
                window.isHidden = true
            }
        }

        let permissionsRoot: () -> AnyView = {
            AnyView(Form { AgentPermissionsSections(injectedModel: permModel) })
        }
        // Unified Permissions home: saved (with legacy migration notice) and unsaved states, top and bottom.
        try await render("permissions-home-saved", title: PermissionPolicyCopy.permissionsTitle, positions: [0, nil]) {
            permissionsRoot()
        }
        permModel.selectPreset(.fullCustody)
        try await render("permissions-home-unsaved", title: PermissionPolicyCopy.permissionsTitle, positions: [0, nil]) {
            permissionsRoot()
        }
        permModel.discardPolicyDraft()

        // Read-only Automation summary shown on Automation & Safety.
        try await render("automation-summary", title: String(localized: "Automation & Safety"), positions: [0]) {
            Form { PermissionsAutomationSummarySection(state: assistantState) }
        }

        // Agent Follow-Up: read-only orchestration state with a link to Permissions.
        try await render("agent-follow-up", title: String(localized: "Agent Follow-Up"), positions: [0]) {
            AgentFollowUpView(injectedModel: followUp)
        }
    }
}
