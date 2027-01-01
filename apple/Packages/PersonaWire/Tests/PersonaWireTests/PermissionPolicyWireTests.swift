import Foundation
import XCTest
@testable import PersonaWire

/// Wire decoding and round-trip coverage for the canonical 3+1 permission policy (#51621).
final class PermissionPolicyWireTests: XCTestCase {
    private let developerVelocityJSON = #"""
    {
      "preset": "developer_velocity",
      "trigger": {
        "automation_tier": "rule_allowlist",
        "external_tier": "read_only_draft",
        "automation_rules": [
          {"id": "alerts", "source": "schedule", "allowed_actions": ["notify"], "target_allowlist": ["ops-room"]}
        ],
        "external_allowed_actions": ["read"]
      },
      "workspace": {"tier": "full_access", "confirm_high_risk_changes": true},
      "personal": {
        "money_spending": {
          "tier": "auto_within_scope",
          "scope": {
            "per_transaction_cap_cents": 2500,
            "daily_cap_cents": 10000,
            "allowed_merchants": ["shop.example"],
            "allowed_channels": ["web"],
            "allowed_recipients": ["me@example.com"]
          }
        },
        "health_privacy": {"tier": "ask_every_time", "scope": {}},
        "speaking_as_owner": {"tier": "disabled", "scope": {}}
      },
      "credentials": {
        "passwords_login": {"tier": "managed_vault_auto_fill", "allowed_vault_targets": ["vault://login/example"]},
        "second_factor": {"tier": "owner_isolated_only"},
        "device_physical_lock": {"tier": "disabled"},
        "policy_settings_mutation": {"tier": "owner_isolated_only"}
      }
    }
    """#

    private let migrationJSON = #"""
    {
      "source": "legacy_mixed",
      "legacy_mixed": true,
      "reconciliation_required": true,
      "reasons": ["legacy workspace fields disagree; the stricter reading wins"],
      "warnings": ["bypassPermissions without autonomous orchestration is a legacy mixed state"]
    }
    """#

    func testDecodesProjectionAndMigrationView() throws {
        let projection = try JSONDecoder().decode(PermissionPolicyProjection.self, from: Data(developerVelocityJSON.utf8))
        XCTAssertEqual(projection.preset, .developerVelocity)
        XCTAssertEqual(projection.policy.trigger.automationTier, .ruleAllowlist)
        XCTAssertEqual(projection.policy.trigger.externalTier, .readOnlyDraft)
        XCTAssertEqual(projection.policy.trigger.automationRules?.first?.id, "alerts")
        XCTAssertEqual(projection.policy.trigger.automationRules?.first?.allowedActions, ["notify"])
        XCTAssertEqual(projection.policy.trigger.externalAllowedActions, ["read"])
        XCTAssertEqual(projection.policy.workspace.tier, .fullAccess)
        XCTAssertTrue(projection.policy.workspace.confirmHighRiskChanges)
        XCTAssertEqual(projection.policy.personal.moneySpending.tier, .autoWithinScope)
        XCTAssertEqual(projection.policy.personal.moneySpending.scope.perTransactionCapCents, 2500)
        XCTAssertEqual(projection.policy.personal.moneySpending.scope.dailyCapCents, 10000)
        XCTAssertEqual(projection.policy.personal.moneySpending.scope.allowedMerchants, ["shop.example"])
        XCTAssertEqual(projection.policy.personal.healthPrivacy.tier, .askEveryTime)
        XCTAssertTrue(projection.policy.personal.healthPrivacy.scope.isEmpty)
        XCTAssertEqual(projection.policy.personal.speakingAsOwner.tier, .disabled)
        XCTAssertEqual(projection.policy.credentials.passwordsLogin.tier, .managedVaultAutoFill)
        XCTAssertEqual(projection.policy.credentials.passwordsLogin.allowedVaultTargets, ["vault://login/example"])
        XCTAssertEqual(projection.policy.credentials.secondFactor.tier, .ownerIsolatedOnly)
        XCTAssertEqual(projection.policy.credentials.devicePhysicalLock.tier, .disabled)
        XCTAssertEqual(projection.policy.credentials.policySettingsMutation.tier, .ownerIsolatedOnly)

        let migration = try JSONDecoder().decode(PermissionMigrationView.self, from: Data(migrationJSON.utf8))
        XCTAssertEqual(migration.source, .legacyMixed)
        XCTAssertTrue(migration.legacyMixed)
        XCTAssertTrue(migration.reconciliationRequired)
        XCTAssertEqual(migration.reasons?.count, 1)
        XCTAssertEqual(migration.warnings?.count, 1)
    }

    func testProjectionRoundTripsWithoutLosingFields() throws {
        let projection = try JSONDecoder().decode(PermissionPolicyProjection.self, from: Data(developerVelocityJSON.utf8))
        let encoded = try JSONEncoder().encode(projection)
        let original = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(developerVelocityJSON.utf8)) as? NSDictionary)
        let roundTripped = try XCTUnwrap(JSONSerialization.jsonObject(with: encoded) as? NSDictionary)
        XCTAssertEqual(original, roundTripped)
        let decodedAgain = try JSONDecoder().decode(PermissionPolicyProjection.self, from: encoded)
        XCTAssertEqual(decodedAgain, projection)
    }

    func testPolicyWriteEncodesPresetOrFullBlocksButNeverBoth() throws {
        let presetData = try JSONEncoder().encode(PermissionPolicyWrite.preset(.fullCustody))
        let presetObject = try XCTUnwrap(JSONSerialization.jsonObject(with: presetData) as? [String: Any])
        XCTAssertEqual(presetObject.count, 1)
        XCTAssertEqual(presetObject["preset"] as? String, "full_custody")

        let projection = try JSONDecoder().decode(PermissionPolicyProjection.self, from: Data(developerVelocityJSON.utf8))
        let policyData = try JSONEncoder().encode(PermissionPolicyWrite.policy(projection.policy))
        let policyObject = try XCTUnwrap(JSONSerialization.jsonObject(with: policyData) as? [String: Any])
        XCTAssertEqual(Set(policyObject.keys), ["trigger", "workspace", "personal", "credentials"])
        XCTAssertNil(policyObject["preset"])
        let policy = try JSONDecoder().decode(PermissionPolicy.self, from: policyData)
        XCTAssertEqual(policy, projection.policy)
        // Every personal domain carries its scope object, which a complete document write requires.
        let personal = try XCTUnwrap(policyObject["personal"] as? [String: Any])
        for domain in ["money_spending", "health_privacy", "speaking_as_owner"] {
            let entry = try XCTUnwrap(personal[domain] as? [String: Any])
            XCTAssertNotNil(entry["scope"], "\(domain) must carry a scope object")
        }
    }

    func testPresetPoliciesMatchServerProjectionFixtures() throws {
        let fixtures: [(PermissionPreset, String)] = [
            (.strictControl, "strict_control"),
            (.developerVelocity, "developer_velocity"),
            (.fullCustody, "full_custody"),
        ]
        for (preset, raw) in fixtures {
            let json = #"""
            {
              "preset": "\#(raw)",
              "trigger": {
                "automation_tier": "\#(preset == .strictControl ? "draft" : preset == .developerVelocity ? "rule_allowlist" : "full_delegation")",
                "external_tier": "\#(preset == .strictControl ? "ignore" : preset == .developerVelocity ? "read_only_draft" : "full_delegation")"
              },
              "workspace": {
                "tier": "\#(preset == .strictControl ? "ask_every_time" : "full_access")",
                "confirm_high_risk_changes": \#(preset == .fullCustody ? "false" : "true")
              },
              "personal": {
                "money_spending": {"tier": "\#(preset == .fullCustody ? "full_delegation" : "ask_every_time")", "scope": {}},
                "health_privacy": {"tier": "\#(preset == .fullCustody ? "full_delegation" : "ask_every_time")", "scope": {}},
                "speaking_as_owner": {"tier": "\#(preset == .fullCustody ? "full_delegation" : "ask_every_time")", "scope": {}}
              },
              "credentials": {
                "passwords_login": {"tier": "\#(preset == .fullCustody ? "full_delegation" : "owner_isolated_only")"},
                "second_factor": {"tier": "\#(preset == .fullCustody ? "full_delegation" : "owner_isolated_only")"},
                "device_physical_lock": {"tier": "\#(preset == .fullCustody ? "full_delegation" : "owner_isolated_only")"},
                "policy_settings_mutation": {"tier": "\#(preset == .fullCustody ? "full_delegation" : "owner_isolated_only")"}
              }
            }
            """#
            let server = try JSONDecoder().decode(PermissionPolicyProjection.self, from: Data(json.utf8))
            let local = try XCTUnwrap(PermissionPolicy.preset(preset))
            XCTAssertEqual(local, server.policy, "preset \(raw) drifted from the server fixture")
        }
        XCTAssertNil(PermissionPolicy.preset(.custom))
    }

    func testUnknownPolicyAndNestedFieldsSurviveMutateAndFullDocumentRoundTrip() throws {
        let json = #"""
        {
          "preset": "developer_velocity",
          "future_block": {"enabled": true, "limit": 3},
          "trigger": {
            "automation_tier": "rule_allowlist",
            "external_tier": "read_only_draft",
            "automation_rules": [
              {"id": "alerts", "source": "schedule", "allowed_actions": ["notify"], "future_rule": {"priority": 2}}
            ],
            "future_trigger": ["a", "b"]
          },
          "workspace": {"tier": "full_access", "confirm_high_risk_changes": true, "future_workspace": "keep"},
          "personal": {
            "future_personal": {"x": 1},
            "money_spending": {
              "tier": "auto_within_scope",
              "future_domain": true,
              "scope": {"per_transaction_cap_cents": 2500, "future_scope": {"cap": 5}}
            },
            "health_privacy": {"tier": "ask_every_time", "scope": {}},
            "speaking_as_owner": {"tier": "disabled", "scope": {}}
          },
          "credentials": {
            "future_credentials": false,
            "passwords_login": {"tier": "managed_vault_auto_fill", "allowed_vault_targets": ["vault://login/example"], "future_credential_domain": "keep"},
            "second_factor": {"tier": "owner_isolated_only"},
            "device_physical_lock": {"tier": "disabled"},
            "policy_settings_mutation": {"tier": "owner_isolated_only"}
          }
        }
        """#
        let projection = try JSONDecoder().decode(PermissionPolicyProjection.self, from: Data(json.utf8))
        XCTAssertNotNil(projection.policy.unknownFields["future_block"])
        XCTAssertNotNil(projection.policy.trigger.unknownFields["future_trigger"])
        XCTAssertNotNil(projection.policy.workspace.unknownFields["future_workspace"])
        XCTAssertNotNil(projection.policy.personal.unknownFields["future_personal"])
        XCTAssertNotNil(projection.policy.personal.moneySpending.unknownFields["future_domain"])
        XCTAssertNotNil(projection.policy.personal.moneySpending.scope.unknownFields["future_scope"])
        XCTAssertNotNil(projection.policy.credentials.unknownFields["future_credentials"])
        XCTAssertNotNil(projection.policy.credentials.passwordsLogin.unknownFields["future_credential_domain"])
        XCTAssertNotNil(projection.policy.trigger.automationRules?.first?.unknownFields["future_rule"])

        // Edit an unrelated tier and encode the full document; every unknown member survives unchanged.
        var policy = projection.policy
        policy.workspace.tier = .autoEdit
        let encoded = try JSONEncoder().encode(PermissionPolicyWrite.policy(policy))
        let written = try XCTUnwrap(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        let original = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(json.utf8)) as? [String: Any])
        XCTAssertEqual(written["future_block"] as? NSDictionary, original["future_block"] as? NSDictionary)
        let writtenTrigger = try XCTUnwrap(written["trigger"] as? [String: Any])
        let originalTrigger = try XCTUnwrap(original["trigger"] as? [String: Any])
        XCTAssertEqual(writtenTrigger["future_trigger"] as? NSArray, originalTrigger["future_trigger"] as? NSArray)
        let writtenRules = try XCTUnwrap(writtenTrigger["automation_rules"] as? [[String: Any]])
        let originalRules = try XCTUnwrap(originalTrigger["automation_rules"] as? [[String: Any]])
        XCTAssertEqual(writtenRules.first?["future_rule"] as? NSDictionary, originalRules.first?["future_rule"] as? NSDictionary)
        let writtenWorkspace = try XCTUnwrap(written["workspace"] as? [String: Any])
        XCTAssertEqual(writtenWorkspace["tier"] as? String, "auto_edit")
        XCTAssertEqual(writtenWorkspace["future_workspace"] as? String, "keep")
        let writtenPersonal = try XCTUnwrap(written["personal"] as? [String: Any])
        XCTAssertNotNil(writtenPersonal["future_personal"])
        let writtenMoney = try XCTUnwrap(writtenPersonal["money_spending"] as? [String: Any])
        XCTAssertEqual(writtenMoney["future_domain"] as? Bool, true)
        let writtenScope = try XCTUnwrap(writtenMoney["scope"] as? [String: Any])
        XCTAssertEqual((writtenScope["future_scope"] as? [String: Any])?["cap"] as? Int, 5)
        let writtenCredentials = try XCTUnwrap(written["credentials"] as? [String: Any])
        XCTAssertEqual(writtenCredentials["future_credentials"] as? Bool, false)
        let writtenPasswords = try XCTUnwrap(writtenCredentials["passwords_login"] as? [String: Any])
        XCTAssertEqual(writtenPasswords["future_credential_domain"] as? String, "keep")

        let decodedAgain = try JSONDecoder().decode(PermissionPolicy.self, from: encoded)
        XCTAssertEqual(decodedAgain, policy)

        // The projection itself also round-trips unknown members.
        let projectionAgain = try JSONDecoder().decode(PermissionPolicyProjection.self, from: try JSONEncoder().encode(projection))
        XCTAssertEqual(projectionAgain, projection)
    }

    func testUnknownTokensAndUnknownPresetSurviveDecoding() throws {
        let json = #"""
        {
          "preset": "future_preset",
          "trigger": {"automation_tier": "future_automation", "external_tier": "read_only_draft"},
          "workspace": {"tier": "future_workspace", "confirm_high_risk_changes": true},
          "personal": {
            "money_spending": {"tier": "ask_every_time", "scope": {}},
            "health_privacy": {"tier": "ask_every_time", "scope": {}},
            "speaking_as_owner": {"tier": "ask_every_time", "scope": {}}
          },
          "credentials": {
            "passwords_login": {"tier": "future_credential"},
            "second_factor": {"tier": "owner_isolated_only"},
            "device_physical_lock": {"tier": "owner_isolated_only"},
            "policy_settings_mutation": {"tier": "owner_isolated_only"}
          }
        }
        """#
        let projection = try JSONDecoder().decode(PermissionPolicyProjection.self, from: Data(json.utf8))
        XCTAssertEqual(projection.preset.rawValue, "future_preset")
        XCTAssertFalse(projection.preset.isSelectable)
        XCTAssertEqual(projection.policy.trigger.automationTier.rawValue, "future_automation")
        XCTAssertEqual(projection.policy.workspace.tier.rawValue, "future_workspace")
        XCTAssertEqual(projection.policy.credentials.passwordsLogin.tier.rawValue, "future_credential")
        let encoded = try JSONEncoder().encode(projection)
        let again = try JSONDecoder().decode(PermissionPolicyProjection.self, from: encoded)
        XCTAssertEqual(again, projection)
    }
}
