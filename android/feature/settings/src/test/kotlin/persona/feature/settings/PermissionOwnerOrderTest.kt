package persona.feature.settings

import kotlin.random.Random
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.yield
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.PermissionPreset
import persona.core.contracts.api.PermissionTier
import persona.core.hub.HubError
import persona.core.hub.HubFailure

/**
 * Seeded random orders of what can happen while the default assistant's permission page is open: refreshes, taps on what
 * was drawn last, a default that changes, and answers that come late, out of order or as failures. In every order a save
 * goes only to the assistant its page showed, and only the newest refresh decides which one is shown.
 */
class PermissionOwnerOrderTest {
    @Test fun fourTiers() = inRandomOrders(::tierSettings, { it.permissionTier }) { hub, random ->
        val model = AgentPermissionsModel(models = null, assistant = hub.client())
        Page(
            model.state,
            owner = { it.config?.manager },
            saved = { it.unifiedTier },
            unfinished = { it.notice },
            busy = { it.loading || it.saving },
            refresh = model::load,
            taps = listOf { drawn ->
                model.saveUnifiedTier(PermissionTier.ALL.random(random), confirmFullAccess = true, shown = drawn)
            },
        )
    }

    @Test fun threePlusOne() = inRandomOrders(::policySettings, { it.permissionPolicy?.preset }) { hub, random ->
        val model = PermissionPolicyModel(hub.client())
        val presets = listOf(PermissionPreset.StrictControl, PermissionPreset.DeveloperVelocity, PermissionPreset.FullCustody)
        Page(
            model.state,
            owner = { it.manager },
            saved = { it.savedPreset },
            unfinished = { state -> state.notice ?: state.pendingConfirmation ?: state.draft.takeIf { state.dirty } },
            busy = { it.loading || it.saving },
            refresh = model::load,
            taps = listOf(
                { _ -> model.selectPreset(presets.random(random)) },
                { drawn -> model.save(shown = drawn) },
                { drawn -> model.downgradeToStrictControl(shown = drawn) },
                { _ -> model.confirmEscalation() },
            ),
        )
    }

    private class Page<S>(
        val state: StateFlow<S>,
        val owner: (S) -> String?,
        val saved: (S) -> Any?,
        /** What must go away with the assistant it belongs to; null when there is nothing. */
        val unfinished: (S) -> Any?,
        val busy: (S) -> Boolean,
        val refresh: suspend () -> Unit,
        /** Each gets what the page showed when it was drawn last. */
        val taps: List<suspend (S) -> Unit>,
    )

    private fun <S> inRandomOrders(
        settings: (String) -> AssistantConfig,
        permission: (AssistantConfig) -> Any?,
        open: (TwoAssistants, Random) -> Page<S>,
    ) = runBlocking {
        for (seed in 1..400) {
            val random = Random(seed)
            val hub = TwoAssistants(settings)
            val page = open(hub, random)
            page.refresh()
            var drawn = page.state.value
            val savedFor = hub.saved.mapValues { mutableSetOf(permission(it.value)) }

            // Answers wait here, each with the number of its refresh; a save's has none.
            val waiting = mutableListOf<Pair<Int?, CompletableDeferred<Unit>>>()
            var refreshes = 0
            suspend fun wait(refresh: Int?) = CompletableDeferred<Unit>().also { waiting += refresh to it }.await()
            hub.afterRead = { wait(++refreshes) }
            hub.duringWrite = { wait(null) }

            suspend fun event(case: String, newestRefresh: Boolean = false, act: () -> Unit) {
                val before = page.state.value
                val sent = hub.writes.size
                act()
                yield()
                val now = page.state.value
                if (page.owner(now) != page.owner(before)) {
                    assertTrue("$case: only the newest refresh brings in another assistant", newestRefresh)
                    assertNull("$case: nothing of the previous one is left", page.unfinished(now))
                }
                hub.saved.forEach { (owner, config) -> savedFor.getValue(owner) += permission(config) }
                assertTrue("$case: shows what was saved for its assistant", page.saved(now) in savedFor.getValue(page.owner(now)!!))
                for ((target, _) in hub.writes.drop(sent)) {
                    assertEquals("$case: saved for the assistant the tap was made for", page.owner(drawn), target)
                }
            }
            suspend fun answer(case: String) {
                val (refresh, answer) = waiting.removeAt(random.nextInt(waiting.size))
                event(case, newestRefresh = refresh == refreshes) {
                    if (random.nextInt(4) > 0) answer.complete(Unit)
                    else answer.completeExceptionally(HubFailure(HubError.Server, status = 503))
                }
            }
            repeat(60) { step ->
                val case = "seed $seed, step $step"
                when (random.nextInt(8)) {
                    0 -> event(case) { launch { page.refresh() } }
                    1 -> hub.default = hub.saved.keys.single { it != hub.default }
                    2 -> drawn = page.state.value
                    3, 4, 5 -> event(case) { launch { page.taps.random(random)(drawn) } }
                    else -> if (waiting.isNotEmpty()) answer(case)
                }
            }
            while (waiting.isNotEmpty()) answer("seed $seed, at the end")

            hub.afterRead = {}
            page.refresh()
            val last = page.state.value
            assertEquals("seed $seed", hub.default, page.owner(last))
            assertEquals("seed $seed", permission(hub.saved.getValue(hub.default)), page.saved(last))
            assertFalse("seed $seed: nothing is left running", page.busy(last))
        }
    }
}
