package persona.feature.assistant.health

import org.junit.Assert.assertEquals
import org.junit.Test
import java.time.ZoneId

class HealthFormattingTest {
    @Test
    fun workoutDaysSplitAtTheDevicesMidnightNotUtcs() {
        val shanghai = ZoneId.of("Asia/Shanghai")
        // 07:30 on 2 March in UTC+8 is still 1 March in UTC.
        assertEquals("2026-03-02", formatLocalDate("2026-03-01T23:30:00Z", shanghai))
        assertEquals("2026-03-01", formatLocalDate("2026-03-01T15:59:59Z", shanghai))
        // West of UTC the other way round.
        assertEquals("2026-02-28", formatLocalDate("2026-03-01T02:00:00Z", ZoneId.of("America/Los_Angeles")))
        // An instant written with its own offset.
        assertEquals("2026-03-02", formatLocalDate("2026-03-02T07:30:00+08:00", shanghai))
    }

    @Test
    fun anUnreadableInstantFallsBackToItsLeadingDate() {
        assertEquals("2026-03-01", formatLocalDate("2026-03-01 garbled", ZoneId.of("UTC")))
        assertEquals("soon", formatLocalDate("soon", ZoneId.of("UTC")))
    }
}
