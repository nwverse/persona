package persona.core.data

import java.time.Instant
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import persona.core.contracts.api.UsageAccount
import persona.core.domain.usage.isStaleAt
import persona.core.rustcore.RustCoreProjections

/** Compare the liveAccounts result before ordering, rounding or reducing it to a widget snapshot. */
internal class ShadowUsageWindowsAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::usageWindows,
) {
    fun observe(accounts: List<UsageAccount>, now: Instant, live: List<UsageAccount>) =
        worker.submit(ProjectionKind.UsageWindows, accounts.size) {
            if (accounts.size > 128 || live.size > accounts.size ||
                accounts.sumOf { it.windows.size.toLong() } > MAX_PROJECTION_RECORDS ||
                accounts.any { it.id.length > 512 || it.sampledAt.length > 64 || (it.staleAt?.length ?: 0) > 64 ||
                    it.windows.any { w -> (w.resetsAt?.length ?: 0) > 64 } }) return@submit ProjectionRule.Unsupported
            // liveAccounts copies the account, not its windows. Repeated IDs would make a copied row ambiguous.
            val positions = accounts.indices.associateBy { accounts[it].id }
            if (positions.size != accounts.size) return@submit ProjectionRule.Unsupported
            val request = buildJsonObject {
                put("now", now.toString())
                put("accounts", JsonArray(accounts.mapIndexed(::input)))
            }
            projectSnapshot(request, project, strict = true) { reply ->
                val result = reply.jsonObject
                val rows = result.getValue("rows").jsonArray
                check(result.size == 2 && rows.size == accounts.size)
                val visible = mutableListOf<String>()
                val kept = live.associateBy { it.id }
                var staleDiffers = false
                var resetsDiffer = false
                for ((i, element) in rows.withIndex()) {
                    val row = element.jsonObject
                    check(row.size == 3 && row.getValue("id").strictText() == i.toString())
                    val account = accounts[i]
                    val local = kept[account.id]
                    val stale = row.getValue("stale")
                    check(stale == JsonPrimitive(true) || stale == JsonPrimitive(false))
                    if (stale != JsonPrimitive(local?.stale ?: account.isStaleAt(now))) staleDiffers = true
                    val windows = row.getValue("windows").jsonArray
                    if (windows.isNotEmpty()) visible.add(i.toString())
                    if (windows.size != (local?.windows?.size ?: 0)) resetsDiffer = true
                    var previous = -1
                    for ((j, index) in windows.withIndex()) {
                        val position = index.jsonPrimitive.int
                        check(index == JsonPrimitive(position) && position > previous && position < account.windows.size)
                        previous = position
                        if (account.windows[position] !== local?.windows?.getOrNull(j)) resetsDiffer = true
                    }
                }
                check(result.getValue("visible").jsonArray.map { it.strictText() } == visible)
                when {
                    staleDiffers -> ProjectionRule.UsageStale
                    visible != live.map { positions.getValue(it.id).toString() } -> ProjectionRule.UsageAccounts
                    resetsDiffer -> ProjectionRule.UsageResets
                    else -> ProjectionRule.Match
                }
            }
        }

    // Keep the original timestamp spellings, including offsets and invalid resets. No labels or account IDs.
    private fun input(index: Int, account: UsageAccount): JsonObject = buildJsonObject {
        put("id", index.toString())
        put("sampled_at", account.sampledAt)
        put("stale", account.stale)
        put("stale_at", account.staleAt)
        put("hide_stale_windows", account.hideStaleWindows)
        put("windows", JsonArray(account.windows.map { window -> buildJsonObject { put("resets_at", window.resetsAt) } }))
    }
}
