package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.voice.OrbColor
import persona.spacepro.voice.OrbRepeat
import persona.spacepro.voice.OrbTargetKind
import persona.spacepro.voice.OrbTween
import persona.spacepro.voice.OrbVisual
import persona.spacepro.voice.VoiceOrbState
import persona.spacepro.voice.VoiceOrbVisuals

/** Phase 2 of the PICO Space Pro client (#21529). Plain JVM: nothing here may load `android.*` or PICO engine classes. */
class SpaceProPhase2Test {

    // region orb

    private val allOrbStates: List<VoiceOrbState> = listOf(
        VoiceOrbState.Idle,
        VoiceOrbState.Starting,
        VoiceOrbState.Listening(""),
        VoiceOrbState.Listening("hi"),
        VoiceOrbState.Dispatching("x"),
        VoiceOrbState.Unavailable(VoiceOrbState.Reason.Recognizer),
        VoiceOrbState.Unavailable(VoiceOrbState.Reason.Permission),
        VoiceOrbState.Unavailable(VoiceOrbState.Reason.NotConnected),
        VoiceOrbState.Error(7),
    )

    private fun OrbColor.inRange() = listOf(r, g, b, a).all { it in 0f..1f }

    private fun OrbVisual.colors() = listOf(coreColor, shellColor, shellEmissive, lightColor) +
        tweens.flatMap { listOfNotNull(it.fromColor, it.toColor) }

    private fun OrbVisual.scaleTween(): OrbTween = tweens.single { it.kind == OrbTargetKind.Scale }

    @Test
    fun orbVisualsStayInRangeForEveryState() {
        for (state in allOrbStates) {
            val visual = VoiceOrbVisuals.of(state)
            assertTrue("$state core inside shell", visual.coreRadiusMeters < visual.shellRadiusMeters)
            assertTrue("$state colours", visual.colors().all { it.inRange() })
            assertTrue("$state shell opacity", visual.shellOpacity in 0f..1f)
            assertTrue("$state root opacity", visual.rootOpacity in 0f..1f)
            assertTrue("$state light", visual.lightIntensity >= 0f)
            for (tween in visual.tweens) {
                assertTrue("$state tween duration", tween.durationSeconds > 0f)
                if (tween.kind == OrbTargetKind.Opacity) {
                    assertTrue(listOfNotNull(tween.fromScalar, tween.toScalar).all { it in 0f..1f })
                }
                if (tween.kind == OrbTargetKind.EmissiveColor) {
                    assertTrue(tween.fromColor != null && tween.toColor != null)
                }
                if (tween.kind == OrbTargetKind.Scale) {
                    assertTrue(tween.fromScalar != null && tween.toScalar != null)
                }
            }
        }
    }

    @Test
    fun orbShellFitsTheVolume() {
        for (side in listOf(0.1f, 0.2f, 0.36f, 1f)) {
            assertTrue(VoiceOrbVisuals.shellRadius(side) <= side / 2f)
        }
        assertEquals(VoiceOrbVisuals.SHELL_RADIUS_M, VoiceOrbVisuals.shellRadius(0.36f), 0f)
        assertEquals(0f, VoiceOrbVisuals.shellRadius(-1f), 0f)
        assertTrue(VoiceOrbVisuals.CORE_RADIUS_M < VoiceOrbVisuals.SHELL_RADIUS_M)
    }

    @Test
    fun listeningStatesBreatheForeverAndFasterThanIdle() {
        for (state in allOrbStates.filter { it.isListening }) {
            val scale = VoiceOrbVisuals.of(state).scaleTween()
            assertTrue("$state breathes", scale.isInfinite && scale.repeat == OrbRepeat.Reverse)
        }
        val idle = VoiceOrbVisuals.of(VoiceOrbState.Idle).scaleTween()
        val listening = VoiceOrbVisuals.of(VoiceOrbState.Listening("")).scaleTween()
        assertTrue(idle.isInfinite && idle.repeat == OrbRepeat.Reverse)
        assertTrue(idle.durationSeconds > listening.durationSeconds)
    }

    @Test
    fun onlyDispatchingSpins() {
        for (state in allOrbStates) {
            val spins = VoiceOrbVisuals.of(state).spinDegreesPerSecond > 0f
            assertEquals("$state", state is VoiceOrbState.Dispatching, spins)
        }
        assertEquals(90f, VoiceOrbVisuals.of(VoiceOrbState.Dispatching("x")).spinDegreesPerSecond, 0f)
        assertEquals(180f, VoiceOrbVisuals.spinAngle(90f, 2f), 0f)
        assertEquals(0f, VoiceOrbVisuals.spinAngle(90f, 4f), 0f)
        assertEquals(90f, VoiceOrbVisuals.spinAngle(90f, 5f), 0f)
        assertEquals(270f, VoiceOrbVisuals.spinAngle(-90f, 1f), 0f)
        for (t in 0..20) assertTrue(VoiceOrbVisuals.spinAngle(90f, t * 0.7f) in 0f..<360f)
    }

    @Test
    fun unavailableAndErrorSettleDown() {
        val unavailable = allOrbStates.filterIsInstance<VoiceOrbState.Unavailable>()
        for (state in unavailable + VoiceOrbState.Error(7)) {
            assertTrue("$state", VoiceOrbVisuals.of(state).tweens.none { it.isInfinite })
        }
        for (state in unavailable) assertTrue(VoiceOrbVisuals.of(state).rootOpacity < 1f)
        assertTrue(VoiceOrbVisuals.of(VoiceOrbState.Error(7)).tweens.isNotEmpty())
        assertNotEquals(
            VoiceOrbVisuals.of(VoiceOrbState.Unavailable(VoiceOrbState.Reason.NotConnected)).coreColor,
            VoiceOrbVisuals.of(VoiceOrbState.Unavailable(VoiceOrbState.Reason.Permission)).coreColor,
        )
    }

    @Test
    fun partialSpeechAddsTheEmissiveAcknowledgement() {
        val quiet = VoiceOrbVisuals.of(VoiceOrbState.Listening(""))
        val speaking = VoiceOrbVisuals.of(VoiceOrbState.Listening("hi"))
        assertTrue(quiet.tweens.none { it.kind == OrbTargetKind.EmissiveColor })
        assertEquals(1, speaking.tweens.count { it.kind == OrbTargetKind.EmissiveColor })
        assertEquals(quiet.scaleTween(), speaking.scaleTween())
        assertEquals(quiet.coreColor, speaking.coreColor)
    }

    @Test
    fun levelOnlyWidensTheListeningBreath() {
        val state = VoiceOrbState.Listening("")
        val calm = VoiceOrbVisuals.of(state, level = 0f)
        val loud = VoiceOrbVisuals.of(state, level = 1f)
        assertEquals(calm.copy(tweens = emptyList()), loud.copy(tweens = emptyList()))
        val calmScale = calm.scaleTween()
        val loudScale = loud.scaleTween()
        assertTrue(
            loudScale.toScalar!! - loudScale.fromScalar!! > calmScale.toScalar!! - calmScale.fromScalar!!,
        )
        assertEquals(calmScale.durationSeconds, loudScale.durationSeconds, 0f)
        assertEquals(loud, VoiceOrbVisuals.of(state, level = 5f))
        assertEquals(calm, VoiceOrbVisuals.of(state, level = -1f))
        assertEquals(VoiceOrbVisuals.of(VoiceOrbState.Idle, 0f), VoiceOrbVisuals.of(VoiceOrbState.Idle, 1f))
    }

    @Test
    fun orbVisualsAreDeterministic() {
        for (state in allOrbStates) assertEquals(VoiceOrbVisuals.of(state), VoiceOrbVisuals.of(state))
        assertFalse(VoiceOrbVisuals.of(VoiceOrbState.Idle) == VoiceOrbVisuals.of(VoiceOrbState.Starting))
        assertEquals(OrbColor(1f, 0f, 0f), OrbColor.rgb(0xFF0000))
        assertEquals(OrbColor(0.5f, 0f, 0f, 0.5f), OrbColor(1f, 0f, 0f, 0.5f).scaled(0.5f))
    }

    // endregion
}
