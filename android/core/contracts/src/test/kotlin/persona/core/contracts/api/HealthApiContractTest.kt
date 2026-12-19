package persona.core.contracts.api

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HealthIntakeEvent
import persona.core.contracts.HealthItemsEvent
import persona.core.contracts.ServerEvent

class HealthApiContractTest {

    @Test
    fun closedSetEnumsFallBackToUnknownForUnrecognizedWireValues() {
        assertEquals(HealthItemKind.UNKNOWN, HealthItemKind.fromWire("sleep_stages_v2"))
        assertEquals(HealthItemKind.UNKNOWN, HealthItemKind.fromWire(null))
        assertEquals(HealthItemKind.WATER, HealthItemKind.fromWire("water"))
        assertEquals(HealthItemKind.PROTEIN, HealthItemKind.fromWire("PROTEIN"))

        assertEquals(HealthItemSource.UNKNOWN, HealthItemSource.fromWire("wear_os_future"))
        assertEquals(HealthItemSource.UNKNOWN, HealthItemSource.fromWire(""))
        assertEquals(HealthItemSource.PERSONA, HealthItemSource.fromWire("persona"))
        assertEquals(HealthItemSource.APPLE_HEALTH, HealthItemSource.fromWire("apple_health"))

        assertEquals(HealthIntakeKind.UNKNOWN, HealthIntakeKind.fromWire("caffeine"))
        assertEquals(HealthIntakeKind.UNKNOWN, HealthIntakeKind.fromWire(null))
        assertEquals(HealthIntakeKind.WATER, HealthIntakeKind.fromWire("water"))
        assertEquals(HealthIntakeKind.PROTEIN, HealthIntakeKind.fromWire("protein"))

        assertEquals(HealthReportKind.UNKNOWN, HealthReportKind.fromWire("dexa_scan"))
        assertEquals(HealthReportKind.CHECKUP, HealthReportKind.fromWire("checkup"))
        assertEquals(HealthReportKind.WORKOUT, HealthReportKind.fromWire("workout"))

        assertEquals(HealthReportStatus.UNKNOWN, HealthReportStatus.fromWire("archived"))
        assertEquals(HealthReportStatus.RECORDED, HealthReportStatus.fromWire("recorded"))
        assertEquals(HealthReportStatus.UNRECORDED, HealthReportStatus.fromWire("unrecorded"))

        assertEquals(HealthTrendMetricKind.UNKNOWN, HealthTrendMetricKind.fromWire("vo2_max"))
        assertEquals(HealthTrendMetricKind.STEPS, HealthTrendMetricKind.fromWire("steps"))
        assertEquals(HealthTrendMetricKind.HEART_RATE, HealthTrendMetricKind.fromWire("heart_rate"))

        assertEquals(HealthTrendsAccessState.UNKNOWN, HealthTrendsAccessState.fromWire("revoked_v2"))
        assertEquals(HealthTrendsAccessState.PERMISSION_REQUIRED, HealthTrendsAccessState.fromWire("permission_required"))

        assertEquals(HealthStrengthStatus.UNKNOWN, HealthStrengthStatus.fromWire("paused"))
        assertEquals(HealthStrengthStatus.AVAILABLE, HealthStrengthStatus.fromWire("available"))

        assertEquals(HealthWorkoutActivity.UNKNOWN, HealthWorkoutActivity.fromWire("rowing"))
        assertEquals(HealthWorkoutActivity.RUNNING, HealthWorkoutActivity.fromWire("running"))
        assertEquals(HealthWorkoutActivity.STRENGTH_TRAINING, HealthWorkoutActivity.fromWire("Strength training"))
        assertEquals(HealthWorkoutActivity.STRENGTH_TRAINING, HealthWorkoutActivity.fromWire("strength_training"))
        assertEquals("Strength training", HealthWorkoutActivity.STRENGTH_TRAINING.wireName)
        assertEquals("Running", HealthWorkoutActivity.RUNNING.wireName)
        assertEquals("Interval training", HealthWorkoutActivity.INTERVAL_TRAINING.wireName)
    }

    @Test
    fun workoutSanitizationNormalizesIdsAndEnforcesServerBounds() {
        // Strict UUID preserved lowercased; non-UUID Health Connect IDs map deterministically to valid UUIDs.
        val validUuid = "ABCDEF01-2345-6789-ABCD-EF0123456789"
        assertEquals(validUuid.lowercase(), HealthDomain.normalizeWorkoutUuid(validUuid))
        val hcUuid1 = HealthDomain.normalizeWorkoutUuid("hc-session-42")
        val hcUuid2 = HealthDomain.normalizeWorkoutUuid("hc-session-42")
        assertEquals(hcUuid1, hcUuid2)
        assertTrue(Regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$").matches(hcUuid1!!))
        assertNull(HealthDomain.normalizeWorkoutUuid("   "))

        // Reject workouts shorter than 600s or with end <= start or > 7 days span.
        val base = HealthWorkoutUpload(
            id = "hc-strength-99",
            title = "A".repeat(260),
            activity = HealthWorkoutActivity.STRENGTH_TRAINING,
            source = "S".repeat(300),
            start = "2026-12-15T06:00:00Z",
            end = "2026-12-15T06:45:00Z",
            enabledAt = "2026-12-15T05:30:00Z", // the caller's consent boundary, before start -> kept as is
            durationSeconds = 2700.0,
            distanceMeters = 5000.0,
            energyKcal = 350.0,
            elevationGainMeters = 25000.0, // exceeds 20000m cap -> must drop
            heartRateAvg = 190.0,
            heartRateMax = 175.0, // avg > max -> avg dropped
            heartRate = listOf(
                HealthWorkoutHeartRatePoint(minute = 10, bpm = 150.0),
                HealthWorkoutHeartRatePoint(minute = 5, bpm = 140.0),
                HealthWorkoutHeartRatePoint(minute = 5, bpm = 141.0), // duplicate minute -> dropped
                HealthWorkoutHeartRatePoint(minute = 999, bpm = 120.0), // beyond span -> dropped
                HealthWorkoutHeartRatePoint(minute = 12, bpm = 350.0), // > 300 bpm -> dropped
            ),
            splits = listOf(
                HealthWorkoutSplit(km = 1, seconds = 360.0),
                HealthWorkoutSplit(km = 2, seconds = 355.0),
                HealthWorkoutSplit(km = 4, seconds = 340.0), // gap in km -> stops here
            ),
        )
        val clean = HealthDomain.sanitizeWorkoutUpload(base)!!
        assertEquals(HealthDomain.normalizeWorkoutUuid("hc-strength-99"), clean.id)
        assertEquals(200, clean.title.toByteArray(Charsets.UTF_8).size)
        assertEquals(256, clean.source.toByteArray(Charsets.UTF_8).size)
        assertEquals("2026-12-15T05:30:00Z", clean.enabledAt)
        assertEquals(2700.0, clean.durationSeconds, 0.0)
        assertNull(clean.elevationGainMeters)
        assertNull(clean.heartRateAvg)
        assertEquals(175.0, clean.heartRateMax!!, 0.01)
        assertEquals(listOf(5, 10), clean.heartRate.map { it.minute })
        assertEquals(listOf(1, 2), clean.splits.map { it.km })

        assertNull(HealthDomain.sanitizeWorkoutUpload(base.copy(durationSeconds = 599.0)))
        assertNull(HealthDomain.sanitizeWorkoutUpload(base.copy(end = "2026-12-15T06:00:00Z")))
        assertNull(HealthDomain.sanitizeWorkoutUpload(base.copy(end = "2026-12-25T06:00:00Z")))

        // Mirrors workouts.go validate(): a missing enabledAt or one after start (before opt-in) is rejected, never
        // rewritten, and a duration longer than the span + 1 s is rejected rather than clamped.
        assertNull(HealthDomain.sanitizeWorkoutUpload(base.copy(enabledAt = "2026-12-15T07:00:00Z")))
        assertNull(HealthDomain.sanitizeWorkoutUpload(base.copy(enabledAt = "")))
        assertNull(HealthDomain.sanitizeWorkoutUpload(base.copy(durationSeconds = 2702.0)))
        assertEquals(2701.0, HealthDomain.sanitizeWorkoutUpload(base.copy(durationSeconds = 2701.0))!!.durationSeconds, 0.0)
        assertEquals(
            "2026-12-15T06:00:00Z",
            HealthDomain.sanitizeWorkoutUpload(base.copy(enabledAt = "2026-12-15T06:00:00Z"))!!.enabledAt,
        )

        // Blank or whitespace-only Health Connect workout title falls back to "Workout report" (matches iOS WorkoutTool.swift).
        assertEquals(
            HealthDomain.WORKOUT_DEFAULT_TITLE,
            HealthDomain.sanitizeWorkoutUpload(base.copy(title = "   "))!!.title,
        )
        assertEquals(
            HealthDomain.WORKOUT_DEFAULT_TITLE,
            HealthDomain.sanitizeWorkoutUpload(base.copy(title = ""))!!.title,
        )
    }

    @Test
    fun healthItemIdPreservesUnknownWireIdentifiersLosslessly() {
        val water = HealthItemId.parse("water")
        val future = HealthItemId.parse("glucose_cgm")
        assertEquals(HealthItemKind.WATER, water.kind)
        assertEquals("water", water.wireValue)
        assertFalse(water.kind == HealthItemKind.UNKNOWN)

        assertEquals(HealthItemKind.UNKNOWN, future.kind)
        assertEquals("glucose_cgm", future.wireValue)
        assertTrue(future.kind == HealthItemKind.UNKNOWN)
    }

    @Test
    fun mergeItemsPreservesUnknownAndHiddenPlatformIdsInOriginalPositions() {
        val supported = setOf(HealthItemKind.WATER, HealthItemKind.PROTEIN)
        val state = HealthItemsState(
            catalog = listOf(
                HealthCatalogItem(HealthItemId.parse("water"), HealthItemSource.PERSONA),
                HealthCatalogItem(HealthItemId.parse("protein"), HealthItemSource.PERSONA),
                HealthCatalogItem(HealthItemId.parse("activity"), HealthItemSource.APPLE_HEALTH),
            ),
            items = listOf(
                HealthItemId.parse("water"),
                HealthItemId.parse("future_ketones"),
                HealthItemId.parse("activity"),
                HealthItemId.parse("protein"),
                HealthItemId.parse("future_bp"),
            ),
            revision = 1L,
            saved = true,
        )
        val offered = HealthDomain.offeredItems(state, supported)
        assertEquals(listOf(HealthItemId.parse("water"), HealthItemId.parse("protein")), offered)

        // User reorders protein before water in the Today editor.
        val merged = HealthDomain.mergeItems(
            stored = state.items,
            shown = listOf(HealthItemId.parse("protein"), HealthItemId.parse("water")),
            supportedKinds = supported,
        )
        assertEquals(
            listOf("protein", "future_ketones", "activity", "water", "future_bp"),
            merged.map { it.wireValue },
        )

        // User hides water while keeping protein enabled -> unknown and hidden platform IDs still remain intact.
        val mergedHideWater = HealthDomain.mergeItems(
            stored = state.items,
            shown = listOf(HealthItemId.parse("protein")),
            supportedKinds = supported,
        )
        assertEquals(
            listOf("protein", "future_ketones", "activity", "future_bp"),
            mergedHideWater.map { it.wireValue },
        )
    }

    @Test
    fun intakeAmountParsingAndGoalRatioEnforceBounds() {
        assertEquals(250.0, HealthDomain.parseIntakeAmount("250", HealthIntakeKind.WATER))
        assertEquals(30.5, HealthDomain.parseIntakeAmount(" 30.5 ", HealthIntakeKind.PROTEIN))
        assertNull(HealthDomain.parseIntakeAmount("0", HealthIntakeKind.WATER))
        assertNull(HealthDomain.parseIntakeAmount("6000", HealthIntakeKind.WATER))
        assertNull(HealthDomain.parseIntakeAmount("600", HealthIntakeKind.PROTEIN))
        assertNull(HealthDomain.parseIntakeAmount("abc", HealthIntakeKind.PROTEIN))
        assertNull(HealthDomain.parseIntakeAmount("100", HealthIntakeKind.UNKNOWN))

        assertEquals(0f, HealthDomain.goalRatio(0.0, 2000), 0.001f)
        assertEquals(0.5f, HealthDomain.goalRatio(1000.0, 2000), 0.001f)
        assertEquals(1f, HealthDomain.goalRatio(3200.0, 2000), 0.001f)
    }

    @Test
    fun parseMemoryEntriesDropsIndexAndReadsFrontmatter() {
        val entries = HealthDomain.parseMemoryEntries(
            listOf(
                MemoryFile(name = "MEMORY.md", content = "# Index\n- goals.md", updatedAt = "2026-12-01T00:00:00Z"),
                MemoryFile(
                    name = "goals.md",
                    content = """
                        ---
                        name: Hydration target
                        description: Aim for 2.2 L daily
                        ---
                        Drink steadily in the morning.
                    """.trimIndent(),
                    updatedAt = "2026-12-10T08:00:00Z",
                ),
                MemoryFile(
                    name = "knee-history.md",
                    content = "# Left knee\nNo pain since autumn.",
                    updatedAt = null,
                ),
            ),
        )
        assertEquals(2, entries.size)
        assertEquals("Hydration target", entries[0].title)
        assertEquals("Aim for 2.2 L daily", entries[0].detail)
        assertEquals("Drink steadily in the morning.", entries[0].body)
        assertEquals("Left knee", entries[1].title)
        assertEquals("No pain since autumn.", entries[1].detail)
    }

    @Test
    fun parseMemoryEntriesUseIndexTitleAndHookAndServerCardsLikeWeb() {
        val entries = HealthDomain.parseMemoryEntries(
            listOf(
                MemoryFile(
                    name = "MEMORY.md",
                    content = "- [Daily water goal](water.md) \u2014 two litres, more on training days\n" +
                        "- [Knee](knee.md)\n- not a link line",
                ),
                MemoryFile(name = "water.md", content = "# hydration notes\nDrink steadily.", updatedAt = "2026-12-01T00:00:00Z"),
                MemoryFile(
                    name = "knee.md",
                    content = "---\nname: Left knee\ndescription: No pain since autumn\n---\nPhysio twice.",
                    updatedAt = "2026-12-05T00:00:00Z",
                ),
                MemoryFile(
                    name = "sleep.md",
                    content = "# raw\nignored",
                    updatedAt = "2026-12-03T00:00:00Z",
                    card = MemoryCard(title = "Sleep window", body = "In bed by 23:00.", description = "Weeknights"),
                ),
            ),
        )
        // Newest first, the index is no entry.
        assertEquals(listOf("knee.md", "sleep.md", "water.md"), entries.map { it.name })
        // The index title wins over frontmatter; the frontmatter description wins over the index hook.
        assertEquals("Knee", entries[0].title)
        assertEquals("No pain since autumn", entries[0].detail)
        // The server's card wins over the file and the index.
        assertEquals("Sleep window", entries[1].title)
        assertEquals("Weeknights", entries[1].detail)
        assertEquals("In bed by 23:00.", entries[1].body)
        // The index title wins over the heading, and its hook fills a missing description.
        assertEquals("Daily water goal", entries[2].title)
        assertEquals("two litres, more on training days", entries[2].detail)
    }

    @Test
    fun memoryFrontmatterTitleWinsOverNameWhereverEachSits() {
        val entry = HealthDomain.parseMemoryEntry("goals.md", "---\nname: Old\ntitle: New\ndescription: d\n---\nbody")
        assertEquals("New", entry.title)
        assertEquals("Old", HealthDomain.parseMemoryEntry("goals.md", "---\nname: Old\n---\nbody").title)
    }

    @Test
    fun serverEventDecodesHealthIntakeAndHealthItemsEvents() {
        val intakeEvent = ServerEvent.decode("""{"type":"health_intake"}""")
        assertEquals(HealthIntakeEvent, intakeEvent)

        val itemsEvent = ServerEvent.decode("""{"type":"health_items","revision":7}""")
        assertEquals(HealthItemsEvent(revision = 7L), itemsEvent)
    }

    @Test
    fun intakeNoteValidationEnforces4096Utf8BytesAndNoNul() {
        assertTrue(HealthDomain.isValidIntakeNote("a".repeat(4096)))
        assertFalse(HealthDomain.isValidIntakeNote("a".repeat(4097)))

        // Multi-byte CJK (3 bytes/char): 1365 chars = 4095 bytes (valid), 1366 chars = 4098 bytes (invalid).
        assertTrue(HealthDomain.isValidIntakeNote("水".repeat(1365)))
        assertFalse(HealthDomain.isValidIntakeNote("水".repeat(1366)))

        // 4-byte emoji: 1024 = 4096 bytes (valid), 1025 = 4100 bytes (invalid).
        assertTrue(HealthDomain.isValidIntakeNote("\uD83D\uDCA7".repeat(1024)))
        assertFalse(HealthDomain.isValidIntakeNote("\uD83D\uDCA7".repeat(1025)))

        // NUL byte rejected directly and stripped cleanly by sanitizeIntakeNote.
        assertFalse(HealthDomain.isValidIntakeNote("whey\u0000shake"))
        assertEquals("wheyshake", HealthDomain.sanitizeIntakeNote("  whey\u0000shake  "))
        assertTrue(HealthDomain.isValidIntakeNote(HealthDomain.sanitizeIntakeNote("whey\u0000shake")))
    }
}
