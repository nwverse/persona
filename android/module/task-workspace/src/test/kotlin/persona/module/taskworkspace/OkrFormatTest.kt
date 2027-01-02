package persona.module.taskworkspace

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import java.time.ZoneId

class OkrFormatTest {
    private val shanghai = ZoneId.of("Asia/Shanghai")
    private val utc = ZoneId.of("UTC")

    @Test
    fun convertsUtcInstantToDeviceZone() {
        assertEquals(
            "2026-12-28 18:15",
            OkrFormat.timestamp("2026-12-28T10:15:00Z", shanghai),
        )
    }

    @Test
    fun rollsCalendarDayAcrossZoneBoundary() {
        assertEquals(
            "2026-12-29 07:30",
            OkrFormat.timestamp("2026-12-28T23:30:00Z", shanghai),
        )
    }

    @Test
    fun preservesExplicitOffsetInstant() {
        assertEquals(
            "2026-12-28 09:15",
            OkrFormat.timestamp("2026-12-28T10:15:00+01:00", utc),
        )
    }

    @Test
    fun dateOnlyAndMalformedValuesFallBack() {
        assertEquals("2026-12-28", OkrFormat.timestamp("2026-12-28", shanghai))
        // Zone-less local text cannot be converted; keep its digits instead of mislabeling them.
        assertEquals(
            "2026-12-28 10:15",
            OkrFormat.timestamp("2026-12-28T10:15:00", shanghai),
        )
        assertNull(OkrFormat.timestamp("not-a-date", shanghai))
        assertNull(OkrFormat.timestamp(null, shanghai))
    }
}
