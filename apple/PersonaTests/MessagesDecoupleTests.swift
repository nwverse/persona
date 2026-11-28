import Foundation
import Testing
import PersonaWire
@testable import Persona

/// Unit tests for vendor-neutral Messages settings, legacy preference migration, capability resolution,
/// and multi-source conversation merging/filtering.
@Suite("Messages decoupling and multi-source provider")
struct MessagesDecoupleTests {
    private func freshDefaults() -> (UserDefaults, String) {
        let name = "messages-decouple-test-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return (defaults, name)
    }

    @Test("MessagesPreference migrates legacy lark keys and shows without any connector")
    @MainActor func preferenceMigratesLegacyKeysAndDecouplesShows() {
        let (defaults, suite) = freshDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        defaults.set(true, forKey: MessagesPreference.legacyEnabledKey)
        defaults.set(true, forKey: MessagesPreference.legacyAgentsOffKey)
        defaults.set(true, forKey: MessagesPreference.legacyCodingAgentsKey)

        let pref = MessagesPreference(defaults: defaults)
        #expect(pref.enabled == true)
        #expect(pref.shows == true)
        #expect(pref.agentsInMessages == false)
        #expect(pref.codingAgentsInMessages == true)

        // Legacy keys are migrated to neutral keys on read.
        #expect(defaults.bool(forKey: MessagesPreference.enabledKey) == true)
        #expect(defaults.object(forKey: MessagesPreference.legacyEnabledKey) == nil)
        #expect(defaults.bool(forKey: MessagesPreference.agentsOffKey) == true)
        #expect(defaults.object(forKey: MessagesPreference.legacyAgentsOffKey) == nil)
        #expect(defaults.bool(forKey: MessagesPreference.codingAgentsKey) == true)
        #expect(defaults.object(forKey: MessagesPreference.legacyCodingAgentsKey) == nil)
    }

    @Test("MessagesPreference toggles individual messaging sources")
    @MainActor func preferenceTracksDisabledSources() {
        let (defaults, suite) = freshDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let pref = MessagesPreference(defaults: defaults)
        #expect(pref.enabled == false)
        #expect(pref.shows == false)
        #expect(pref.isSourceEnabled("work_chat") == true)
        #expect(pref.isSourceEnabled("community_dm") == true)

        pref.setSource("community_dm", enabled: false)
        #expect(pref.isSourceEnabled("community_dm") == false)
        #expect(pref.isSourceEnabled("work_chat") == true)

        let reloaded = MessagesPreference(defaults: defaults)
        #expect(reloaded.isSourceEnabled("community_dm") == false)
        #expect(reloaded.isSourceEnabled("work_chat") == true)

        reloaded.setSource("community_dm", enabled: true)
        #expect(reloaded.isSourceEnabled("community_dm") == true)
    }

    @Test("MessagingCapabilities handles minimal read-only, explicit send, and v1 compatibility")
    func capabilitiesResolution() {
        let minimal = MessagingCapabilities(capabilities: [])
        #expect(minimal.canSend == false)
        #expect(minimal.canRead == false)
        #expect(minimal.isReadOnly == true)
        #expect(minimal.hasAccounts == false)
        #expect(minimal.hasPinned == false)

        let explicitReadOnly = MessagingCapabilities(capabilities: ["send", "read_only", "read"])
        #expect(explicitReadOnly.canSend == false)
        #expect(explicitReadOnly.isReadOnly == true)
        #expect(explicitReadOnly.canRead == true)

        let interactive = MessagingCapabilities(capabilities: ["send", "read", "pinned", "accounts"])
        #expect(interactive.canSend == true)
        #expect(interactive.canRead == true)
        #expect(interactive.isReadOnly == false)
        #expect(interactive.hasPinned == true)
        #expect(interactive.hasAccounts == true)
        #expect(interactive.hasReactions == false)

        // Existing v1 interactive sources without explicit "send"/"read" keep write/read support.
        let legacyInteractive = MessagingCapabilities(capabilities: ["mentions", "attachments", "reactions"])
        #expect(legacyInteractive.canSend == true)
        #expect(legacyInteractive.canRead == true)
        #expect(legacyInteractive.isReadOnly == false)
    }

    @Test("Multi-source merge isolates identical conversation IDs and supports source filtering")
    func multiSourceMergeAndFilter() {
        var work = LarkConversation(id: "conv-1", name: "Engineering", isGroup: true, unread: 2,
                                    preview: "Deploy ready", sourceID: "work_chat", sourceName: "Work Chat")
        work.updatedAt = Date(timeIntervalSince1970: 200)

        var dm = LarkConversation(id: "conv-1", name: "Alex", isGroup: false, unread: 1,
                                  preview: "Hey there", sourceID: "community_dm", sourceName: "Community DM")
        dm.updatedAt = Date(timeIntervalSince1970: 300)

        #expect(work.key != dm.key)

        let merged = LarkAgentFeed.mergeSources([[work], [dm]])
        #expect(merged.map(\.key) == [dm.key, work.key])

        let allRows = LarkAgentFeed.rows(chats: merged, loaded: merged, more: false,
                                         agents: [], coding: [], query: "", scope: .all, unreadOnly: false)
        #expect(allRows.map(\.id) == [dm.key, work.key])

        let dmOnly = LarkAgentFeed.rows(chats: merged, loaded: merged, more: false,
                                        agents: [], coding: [], query: "", scope: .source("community_dm"), unreadOnly: false)
        #expect(dmOnly.map(\.id) == [dm.key])

        let workOnly = LarkAgentFeed.rows(chats: merged, loaded: merged, more: false,
                                          agents: [], coding: [], query: "", scope: .source("work_chat"), unreadOnly: false)
        #expect(workOnly.map(\.id) == [work.key])
    }
}
