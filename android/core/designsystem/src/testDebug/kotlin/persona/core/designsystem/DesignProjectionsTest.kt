package persona.core.designsystem

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.BuiltinDrivers
import persona.core.contracts.PaseoAgent
import persona.core.contracts.Session
import persona.core.domain.StarPromptEvent
import persona.core.domain.StarPromptStep
import persona.core.domain.starPromptAfter

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class DesignProjectionsTest {
    private val context: Context = ApplicationProvider.getApplicationContext()

    @After fun reset() {
        designProjections = null
        context.getSharedPreferences(StarPromptStore.NAME, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @Test fun storeReportsTheSameStepAndOneClockReadingEvenForRepeatedEvents() {
        var now = 1_798_761_600_000L
        val store = StarPromptStore(context) { ++now }
        val events = mutableListOf<StarPromptEvent>()
        var observed: StarPromptStep? = null
        designProjections = DesignProjections({ before, event, instant, step ->
            assertSame(store.state.value, before)
            assertEquals(1_798_761_600_001L + events.size, instant)
            assertEquals(starPromptAfter(before, event, instant), step)
            events.add(event)
            observed = step
        }, { _, _, _ -> error("unexpected name") })
        store.launched()
        store.later()
        assertSame(observed?.state, store.state.value)
        store.hidePill()
        assertTrue(store.onboarded())
        assertFalse(store.onboarded())
        store.starred()
        assertEquals(listOf(StarPromptEvent.Launch, StarPromptEvent.Later, StarPromptEvent.HidePill,
            StarPromptEvent.Onboarded, StarPromptEvent.Onboarded, StarPromptEvent.Star), events)
        assertEquals(1_798_761_600_006L, now)
        assertSame(observed?.state, store.state.value)
        assertEquals(store.state.value, StarPromptStore(context).state.value)
        designProjections = null
        store.launched()
        assertEquals(6, events.size)
        assertEquals(2, store.state.value.launches)
    }

    @Test fun sessionReaderDoesNotMistakeDescriptorsOrModelVendorsForAnEngine() {
        val calls = mutableListOf<Triple<String, String?, String>>()
        designProjections = DesignProjections({ _, _, _, _ -> error("unexpected event") }, { kind, label, name ->
            calls.add(Triple(kind, label, name))
        })
        val base = Session(sessionId = "s")
        for (kind in listOf(null, "codex", "traecli", "pi", "omp", "other")) {
            val session = base.copy(agent = kind, agentLabelHint = if (kind == "other") "label" else null)
            val name = session.agentMark!!.name
            assertEquals(Triple(kind.orEmpty(), session.agentLabelHint, name), calls.last())
        }
        base.copy(assistant = true).agentMark
        base.copy(agent = PaseoAgent, launcher = "codex").agentMark
        base.copy(driver = BuiltinDrivers.Codex).agentMark
        base.copy(agent = "other", model = "gpt-4").agentMark
        assertEquals(6, calls.size)
    }
}
