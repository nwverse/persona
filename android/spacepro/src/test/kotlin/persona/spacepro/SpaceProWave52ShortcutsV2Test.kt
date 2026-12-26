package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.state.ShortcutCategory
import persona.spacepro.state.SpatialShortcutCatalog
import persona.spacepro.state.SpatialShortcutV2Action
import persona.spacepro.state.SpatialShortcutV2Resolver
import kotlin.random.Random

class SpaceProWave52ShortcutsV2Test {

    @Test
    fun resolvesAllV2ChordsWithZeroV1Conflict() {
        assertEquals(
            SpatialShortcutV2Action.ToggleCheatSheet,
            SpatialShortcutV2Resolver.resolveV2(
                keyCode = SpatialShortcutV2Resolver.KEYCODE_SLASH,
                metaPressed = true,
                ctrlPressed = false,
                altPressed = false,
                shiftPressed = false,
            ),
        )
        assertEquals(
            SpatialShortcutV2Action.ToggleCheatSheet,
            SpatialShortcutV2Resolver.resolveV2(
                keyCode = SpatialShortcutV2Resolver.KEYCODE_SLASH,
                metaPressed = false,
                ctrlPressed = true,
                altPressed = false,
                shiftPressed = true,
            ),
        )
        assertEquals(
            SpatialShortcutV2Action.OpenSettingsShift,
            SpatialShortcutV2Resolver.resolveV2(
                keyCode = SpatialShortcutV2Resolver.KEYCODE_S,
                metaPressed = true,
                ctrlPressed = false,
                altPressed = false,
                shiftPressed = true,
            ),
        )
        assertEquals(
            SpatialShortcutV2Action.ToggleVoiceMute,
            SpatialShortcutV2Resolver.resolveV2(
                keyCode = SpatialShortcutV2Resolver.KEYCODE_M,
                metaPressed = false,
                ctrlPressed = true,
                altPressed = false,
                shiftPressed = true,
            ),
        )
        assertEquals(
            SpatialShortcutV2Action.PreviousPane,
            SpatialShortcutV2Resolver.resolveV2(
                keyCode = SpatialShortcutV2Resolver.KEYCODE_LEFT_BRACKET,
                metaPressed = true,
                ctrlPressed = false,
                altPressed = false,
                shiftPressed = false,
            ),
        )
        assertEquals(
            SpatialShortcutV2Action.NextPane,
            SpatialShortcutV2Resolver.resolveV2(
                keyCode = SpatialShortcutV2Resolver.KEYCODE_RIGHT_BRACKET,
                metaPressed = false,
                ctrlPressed = true,
                altPressed = false,
                shiftPressed = false,
            ),
        )
    }

    @Test
    fun neverHijacksEditingTerminalCtrlOrAltChords() {
        val editingKeys = listOf(29, 31, 50, 52, 54) // A, C, V, X, Z
        for (key in editingKeys) {
            assertNull(SpatialShortcutV2Resolver.resolveV2(key, metaPressed = true, ctrlPressed = false, altPressed = false, shiftPressed = false))
            assertNull(SpatialShortcutV2Resolver.resolveV2(key, metaPressed = false, ctrlPressed = true, altPressed = false, shiftPressed = true))
        }

        // Terminal active passes Ctrl+<key> straight through while Meta/Cmd still resolves.
        val v2Keys = listOf(
            SpatialShortcutV2Resolver.KEYCODE_SLASH,
            SpatialShortcutV2Resolver.KEYCODE_S,
            SpatialShortcutV2Resolver.KEYCODE_M,
            SpatialShortcutV2Resolver.KEYCODE_LEFT_BRACKET,
            SpatialShortcutV2Resolver.KEYCODE_RIGHT_BRACKET,
        )
        assertEquals(
            SpatialShortcutV2Action.ToggleCheatSheet,
            SpatialShortcutV2Resolver.resolveV2(
                keyCode = SpatialShortcutV2Resolver.KEYCODE_SLASH,
                metaPressed = true,
                ctrlPressed = false,
                altPressed = false,
                shiftPressed = false,
                terminalActive = true,
            ),
        )
        for (key in v2Keys) {
            for (shift in listOf(false, true)) {
                assertNull(
                    SpatialShortcutV2Resolver.resolveV2(
                        keyCode = key,
                        metaPressed = false,
                        ctrlPressed = true,
                        altPressed = false,
                        shiftPressed = shift,
                        terminalActive = true,
                    ),
                )
                assertNull(
                    SpatialShortcutV2Resolver.resolveV2(
                        keyCode = key,
                        metaPressed = true,
                        ctrlPressed = false,
                        altPressed = true,
                        shiftPressed = shift,
                    ),
                )
            }
        }
    }

    @Test
    fun exhaustiveV1AndV2MatrixHasZeroConflictsAndCatalogIsComplete() {
        for (keyCode in 0..160) {
            for (meta in listOf(false, true)) {
                for (ctrl in listOf(false, true)) {
                    for (shift in listOf(false, true)) {
                        assertFalse(
                            "Conflict on keyCode=$keyCode meta=$meta ctrl=$ctrl shift=$shift",
                            SpatialShortcutV2Resolver.hasV1Conflict(
                                keyCode = keyCode,
                                metaPressed = meta,
                                ctrlPressed = ctrl,
                                altPressed = false,
                                shiftPressed = shift,
                            ),
                        )
                    }
                }
            }
        }

        val entries = SpatialShortcutCatalog.ENTRIES
        assertEquals(entries.size, entries.map { it.id }.toSet().size)
        for (cat in ShortcutCategory.entries) {
            assertTrue("Category $cat empty", SpatialShortcutCatalog.entriesFor(cat).isNotEmpty())
        }
        assertEquals(entries.size, ShortcutCategory.entries.sumOf { SpatialShortcutCatalog.entriesFor(it).size })
        // Verify Meta/Cmd navigation chords still resolve while terminalActive = true.
        assertEquals(
            SpatialShortcutV2Action.NextPane,
            SpatialShortcutV2Resolver.resolveV2(
                keyCode = SpatialShortcutV2Resolver.KEYCODE_RIGHT_BRACKET,
                metaPressed = true,
                ctrlPressed = false,
                altPressed = false,
                shiftPressed = false,
                terminalActive = true,
            ),
        )
    }

    @Test
    fun seededPropertyTestPlainKeysWithoutModifierNeverResolveV2() {
        val rng = Random(52_052L)
        repeat(500) {
            val key = rng.nextInt(0, 200)
            assertNull(
                SpatialShortcutV2Resolver.resolveV2(
                    keyCode = key,
                    metaPressed = false,
                    ctrlPressed = false,
                    altPressed = rng.nextBoolean(),
                    shiftPressed = rng.nextBoolean(),
                    terminalActive = rng.nextBoolean(),
                ),
            )
        }
    }
}
