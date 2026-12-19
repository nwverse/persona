package persona.spacepro

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialCustomDeskPreset
import persona.spacepro.state.SpatialDeskPresetKind
import persona.spacepro.state.SpatialTypographyScale
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorkspacePrefs
import persona.spacepro.state.SpatialWorkspaceSnapshot
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.SpatialTokens
import java.io.File

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave27TypographyAndCustomPresetsTest {

    @Test
    fun typographyScaleParsesPrefKeysAndEnforcesMonotonicMicroOledReadableBounds() {
        assertEquals(SpatialTypographyScale.Compact, SpatialTypographyScale.fromPrefKey("compact"))
        assertEquals(SpatialTypographyScale.Compact, SpatialTypographyScale.fromPrefKey("  DENSE "))
        assertEquals(SpatialTypographyScale.Standard, SpatialTypographyScale.fromPrefKey("standard"))
        assertEquals(SpatialTypographyScale.Standard, SpatialTypographyScale.fromPrefKey(null))
        assertEquals(SpatialTypographyScale.Standard, SpatialTypographyScale.fromPrefKey("unknown_key"))
        assertEquals(SpatialTypographyScale.Comfortable, SpatialTypographyScale.fromPrefKey("comfortable"))
        assertEquals(SpatialTypographyScale.Comfortable, SpatialTypographyScale.fromPrefKey("LARGE"))

        assertTrue(SpatialTypographyScale.Compact.factor < SpatialTypographyScale.Standard.factor)
        assertTrue(SpatialTypographyScale.Standard.factor < SpatialTypographyScale.Comfortable.factor)
        assertEquals(1.0f, SpatialTypographyScale.Standard.factor, 0.0001f)

        val compactMeta = SpatialTypographyScale.Compact.scaleSp(SpatialTokens.MetaFontSize.value)
        val standardMeta = SpatialTypographyScale.Standard.scaleSp(SpatialTokens.MetaFontSize.value)
        val comfortableMeta = SpatialTypographyScale.Comfortable.scaleSp(SpatialTokens.MetaFontSize.value)
        assertTrue("Compact metadata must stay >= 13 sp for Micro-OLED legibility", compactMeta >= 13f)
        assertEquals(SpatialTokens.MetaFontSize.value, standardMeta, 0.001f)
        assertTrue(compactMeta < standardMeta && standardMeta < comfortableMeta)

        val compactBody = SpatialTypographyScale.Compact.scaleSp(SpatialTokens.BodyFontSize.value, minSp = 15.5f)
        val standardBody = SpatialTypographyScale.Standard.scaleSp(SpatialTokens.BodyFontSize.value, minSp = 15.5f)
        val comfortableBody = SpatialTypographyScale.Comfortable.scaleSp(SpatialTokens.BodyFontSize.value, minSp = 15.5f)
        assertTrue("Compact body must stay >= 15.5 sp", compactBody >= 15.5f)
        assertEquals(SpatialTokens.BodyFontSize.value, standardBody, 0.001f)
        assertTrue(compactBody < standardBody && standardBody < comfortableBody)
    }

    @Test
    fun customPresetCodecNormalizesNamesDeduplicatesBoundsCapacityAndSurvivesCorruption() {
        assertEquals("", SpatialWorkspacePrefs.normalizePresetName("   \n\t  "))
        assertEquals("Deep Review Desk", SpatialWorkspacePrefs.normalizePresetName("  Deep\n\t  Review   Desk  "))
        assertEquals(
            SpatialCustomDeskPreset.MAX_NAME_LENGTH,
            SpatialWorkspacePrefs.normalizePresetName("A".repeat(80)).length,
        )

        assertEquals(
            "spatial_custom_desk_presets_v1_legacy",
            SpatialWorkspacePrefs.customPresetsStorageKeyForHub(null),
        )
        assertEquals(
            "spatial_custom_desk_presets_v1_hub-studio_1",
            SpatialWorkspacePrefs.customPresetsStorageKeyForHub("hub-studio/1"),
        )

        val snap1 = SpatialWorkspaceSnapshot(
            detachedAgentKeys = listOf(SessionKey("m1", "s1")),
            remoteScreenMachineId = "m1",
            overviewOpen = true,
            sidebarCollapsed = true,
            primaryDestination = PrimaryDestination.Agents,
            agentFilter = AgentQuickFilter.NeedsYou,
        )
        val snap2 = SpatialWorkspaceSnapshot(
            sidebarCollapsed = false,
            primaryDestination = PrimaryDestination.Assistant,
            selectedMachineId = "m2",
        )

        // Upsert rejects blank names and empty snapshots.
        assertNull(SpatialWorkspacePrefs.upsertCustomPreset(emptyList(), "   ", snap1))
        assertNull(SpatialWorkspacePrefs.upsertCustomPreset(emptyList(), "Valid", SpatialWorkspaceSnapshot()))

        // Upsert prepends new items, updates case-insensitive duplicates preserving id, and caps at MAX_CUSTOM_PRESETS.
        var list = emptyList<SpatialCustomDeskPreset>()
        var idSeq = 0
        for (i in 1..8) {
            val res = SpatialWorkspacePrefs.upsertCustomPreset(
                existing = list,
                rawName = "Desk $i",
                snapshot = if (i % 2 == 0) snap2 else snap1,
                nowMs = 1_000L + i,
                newId = { "preset-${++idSeq}" },
            )!!
            list = res.second
        }
        assertEquals(SpatialWorkspacePrefs.MAX_CUSTOM_PRESETS, list.size)
        assertEquals(listOf("Desk 8", "Desk 7", "Desk 6", "Desk 5", "Desk 4", "Desk 3"), list.map { it.name })

        // Case-insensitive update preserves existing id and promotes to top.
        val targetId = list.first { it.name == "Desk 5" }.id
        val updatedPair = SpatialWorkspacePrefs.upsertCustomPreset(
            existing = list,
            rawName = "  desk 5 ",
            snapshot = snap2,
            nowMs = 9_999L,
            newId = { "should-not-allocate" },
        )!!
        assertEquals(targetId, updatedPair.first.id)
        assertEquals("desk 5", updatedPair.first.name)
        assertEquals(targetId, updatedPair.second.first().id)
        assertEquals(SpatialWorkspacePrefs.MAX_CUSTOM_PRESETS, updatedPair.second.size)

        // Round-trip encode/decode preserves exact snapshots, order, ids, and timestamps.
        val encoded = SpatialWorkspacePrefs.encodeCustomPresets(updatedPair.second)
        val decoded = SpatialWorkspacePrefs.decodeCustomPresets(encoded)
        assertEquals(updatedPair.second, decoded)

        // Corruption & malformed entries are skipped gracefully.
        assertTrue(SpatialWorkspacePrefs.decodeCustomPresets(null).isEmpty())
        assertTrue(SpatialWorkspacePrefs.decodeCustomPresets("not-json").isEmpty())
        assertTrue(SpatialWorkspacePrefs.decodeCustomPresets("{}").isEmpty())
        val mixedCorrupt = """[
            "bad-element",
            {"id":"","name":"MissingId","snapshot":{"primary_destination":"Agents"}},
            {"id":"dup","name":"First","updated_at_ms":123,"snapshot":{"primary_destination":"Agents","sidebar_collapsed":true}},
            {"id":"dup","name":"DuplicateIdIgnored","snapshot":{"primary_destination":"Assistant"}},
            {"id":"empty-snap","name":"EmptySnap","snapshot":{}},
            {"id":"good2","name":"  Good   Two  ","updated_at_ms":-5,"snapshot":{"primary_destination":"Assistant","overview_open":true}}
        ]"""
        val recovered = SpatialWorkspacePrefs.decodeCustomPresets(mixedCorrupt)
        assertEquals(2, recovered.size)
        assertEquals("dup", recovered[0].id)
        assertEquals("First", recovered[0].name)
        assertEquals(123L, recovered[0].updatedAtMs)
        assertEquals("good2", recovered[1].id)
        assertEquals("Good Two", recovered[1].name)
        assertEquals(0L, recovered[1].updatedAtMs)

        // Remove deletes only the matching id.
        val afterRemove = SpatialWorkspacePrefs.removeCustomPreset(recovered, "dup")
        assertEquals(listOf("good2"), afterRemove.map { it.id })
    }

    @Test
    fun controllerManagesTypographyScaleAndGenerationFencedCustomDeskPresets() = runTest {
        val controller = SpatialAppController(scope = backgroundScope)
        assertEquals(SpatialTypographyScale.Standard, controller.state.value.spatialTypographyScale)

        controller.setSpatialTypographyScale(context = null, scale = SpatialTypographyScale.Comfortable)
        assertEquals(SpatialTypographyScale.Comfortable, controller.state.value.spatialTypographyScale)

        // Unpaired mode rejects saving custom desk presets.
        assertNull(controller.saveCustomDeskPreset(context = null, name = "Unpaired Desk"))

        val scopeHub = HubScope("hub-wave27", "inst-27")
        val machine = Machine(id = "m-studio", name = "Mac Studio", online = true)
        val agentSession = Session(
            machineId = "m-studio",
            sessionId = "agent-1",
            title = "SpacePro Refactor",
            assistant = false,
            status = "working",
        )
        val assistantSession = Session(
            machineId = "m-studio",
            sessionId = "asst-main",
            title = "Assistant",
            assistant = true,
            status = "idle",
        )
        controller.seedTestStateForTest(
            state = SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://studio.example.test", scopeHub.hubId, ConnectionState.Online),
                machines = listOf(machine),
                sessions = listOf(assistantSession, agentSession),
                selectedAssistantSessionKey = assistantSession.key,
                spatialTypographyScale = controller.state.value.spatialTypographyScale,
            ),
        )
        val liveGen = controller.currentHubGenForTest()
        assertEquals(SpatialTypographyScale.Comfortable, controller.state.value.spatialTypographyScale)
        controller.setSpatialTypographyScale(context = null, scale = SpatialTypographyScale.Compact)

        // Configure desk state: Agents destination + NeedsYou filter + collapsed sidebar, then save named preset.
        controller.selectPrimaryDestination(PrimaryDestination.Agents, expectedHubGen = liveGen)
        controller.selectAgentFilter(AgentQuickFilter.NeedsYou)
        controller.toggleSidebarCollapsed(context = null)
        assertTrue(controller.state.value.sidebarCollapsed)

        // Wrong hub generation MUST be rejected cleanly by fence.
        assertNull(controller.saveCustomDeskPreset(context = null, name = "Stale Gen", expectedHubGen = liveGen + 99L))
        assertTrue(controller.state.value.customDeskPresets.isEmpty())

        val saved = controller.saveCustomDeskPreset(context = null, name = "  Review   Bay  ", expectedHubGen = liveGen)
        assertNotNull(saved)
        assertEquals("Review Bay", saved!!.name)
        assertEquals(PrimaryDestination.Agents, saved.snapshot.primaryDestination)
        assertEquals(AgentQuickFilter.NeedsYou, saved.snapshot.agentFilter)
        assertEquals(true, saved.snapshot.sidebarCollapsed)
        assertEquals(saved.id, controller.state.value.activeCustomDeskPresetId)
        assertEquals(1, controller.state.value.customDeskPresets.size)

        // Switching to built-in Focus preset clears activeCustomDeskPresetId and moves to Assistant.
        controller.applyDeskPreset(context = null, preset = SpatialDeskPresetKind.Focus, expectedHubGen = liveGen)
        assertEquals(PrimaryDestination.Assistant, controller.state.value.primaryDestination)
        assertEquals(SpatialDeskPresetKind.Focus, controller.state.value.activeDeskPreset)
        assertNull(controller.state.value.activeCustomDeskPresetId)

        // Applying custom preset with stale generation fails; current generation restores Agents + NeedsYou + collapsed sidebar.
        assertFalse(controller.applyCustomDeskPreset(context = null, presetId = saved.id, expectedHubGen = liveGen + 1L))
        assertTrue(controller.applyCustomDeskPreset(context = null, presetId = saved.id, expectedHubGen = liveGen))
        assertEquals(PrimaryDestination.Agents, controller.state.value.primaryDestination)
        assertEquals(AgentQuickFilter.NeedsYou, controller.state.value.agentFilter)
        assertTrue(controller.state.value.sidebarCollapsed)
        assertEquals(saved.id, controller.state.value.activeCustomDeskPresetId)
        assertNull(controller.state.value.activeDeskPreset)

        // Deleting with stale generation fails; deleting with current generation removes preset and clears active id.
        assertFalse(controller.deleteCustomDeskPreset(context = null, presetId = saved.id, expectedHubGen = liveGen + 1L))
        assertTrue(controller.deleteCustomDeskPreset(context = null, presetId = saved.id, expectedHubGen = liveGen))
        assertTrue(controller.state.value.customDeskPresets.isEmpty())
        assertNull(controller.state.value.activeCustomDeskPresetId)
        assertFalse(controller.deleteCustomDeskPreset(context = null, presetId = saved.id, expectedHubGen = liveGen))

        // Teardown (exitDemo) MUST clear per-hub custom presets while preserving global spatialTypographyScale!
        val saved2 = controller.saveCustomDeskPreset(context = null, name = "Temp Desk", expectedHubGen = liveGen)
        assertNotNull(saved2)
        controller.exitDemo()
        assertTrue(controller.state.value.customDeskPresets.isEmpty())
        assertNull(controller.state.value.activeCustomDeskPresetId)
        assertEquals(
            "Global typography comfort scale must persist across disconnect/exitDemo",
            SpatialTypographyScale.Compact,
            controller.state.value.spatialTypographyScale,
        )
    }

    @Test
    fun wave27StringsHaveExactThreeLocaleParityAndCleanUiTokens() {
        val moduleRoot = resolveSpaceProModuleRoot()
        val expectedKeys = listOf(
            "spacepro_typography_scale_title",
            "spacepro_typography_scale_subtitle",
            "spacepro_typography_scale_compact",
            "spacepro_typography_scale_standard",
            "spacepro_typography_scale_comfortable",
            "spacepro_typography_scale_preview_title",
            "spacepro_typography_scale_preview_meta",
            "spacepro_desk_custom_presets_title",
            "spacepro_desk_custom_presets_count",
            "spacepro_desk_custom_preset_name_placeholder",
            "spacepro_desk_custom_preset_save",
            "spacepro_desk_custom_presets_empty",
            "spacepro_desk_custom_preset_delete",
            "spacepro_desk_custom_preset_confirm_delete",
            "spacepro_desk_custom_preset_summary_windows",
        )
        for (dir in listOf("values", "values-zh", "values-ja")) {
            val xml = File(moduleRoot, "src/main/res/$dir/strings.xml").readText()
            for (key in expectedKeys) {
                val match = Regex("""<string name="$key">([^<]+)</string>""").find(xml)
                assertTrue("Missing or empty string '$key' in $dir/strings.xml", match != null && match.groupValues[1].isNotBlank())
                if (dir == "values") {
                    assertFalse(
                        "Everyday-first English copy for '$key' must not contain 'hub'",
                        Regex("""\bhub\b""", RegexOption.IGNORE_CASE).containsMatchIn(match!!.groupValues[1]),
                    )
                }
            }
        }
        val deskPresetsSource = File(moduleRoot, "src/main/kotlin/persona/spacepro/ui/SpatialDeskPresetsUi.kt").readText()
        assertFalse(
            "SpatialDeskPresetsUi.kt should use palette.onAccent instead of hardcoded Color.White",
            deskPresetsSource.contains("Color.White"),
        )
        val comfortSource = File(moduleRoot, "src/main/kotlin/persona/spacepro/ui/SpatialDisplayComfortSection.kt").readText()
        assertFalse(
            "SpatialDisplayComfortSection.kt must use Cloud Crystal semantic tokens (no Color(...) literals)",
            Regex("""Color\s*\(\s*0x""").containsMatchIn(comfortSource),
        )
    }

    private fun resolveSpaceProModuleRoot(): File {
        val candidates = listOf(File("."), File("android/spacepro"), File("spacepro"))
        return candidates.first { File(it, "src/main/AndroidManifest.xml").isFile }
    }
}
