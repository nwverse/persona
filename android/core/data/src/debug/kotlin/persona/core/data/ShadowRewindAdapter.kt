package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import persona.core.contracts.ConversationBranch
import persona.core.contracts.FeedItem
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.TailBranch
import persona.core.contracts.UndeliveredReason
import persona.core.domain.rewind.BranchViewState
import persona.core.domain.rewind.EditActionLabel
import persona.core.domain.rewind.EditBlockReason
import persona.core.domain.rewind.RewindConfirmNotice
import persona.core.domain.rewind.RewindEligibility
import persona.core.domain.rewind.SelectedBranch
import persona.core.domain.sort.ownQueued
import persona.core.rustcore.RustCoreProjections

/** Only compare the scoped candidate and the selected snapshot. Never serialize a session, item or card body. */
internal class ShadowRewindAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::rewindEdit,
) {
    fun edit(session: Session, item: Item, readOnly: Boolean, sending: Boolean, queued: Boolean, assistant: Boolean,
        hasImages: Boolean, imageOnly: Boolean, local: RewindEligibility) = worker.submit(ProjectionKind.EditEligibility, 1) {
        if (session.sessionId.length > 512 || item.id.length > 512 || session.sessionId.isBlank() || item.id.isBlank() ||
            (session.agent?.length ?: 0) > 512 || item.role.length > 128 || item.kind.length > 128 ||
            session.pendingInteractions < 0 || (session.undelivered?.size ?: 0) > MAX_PROJECTION_RECORDS) {
            return@submit ProjectionRule.Unsupported
        }
        val input = buildJsonObject {
            // The chat menu uses the default viewer role. Local action availability is applied after this decision.
            put("viewer_role", "full")
            put("session", buildJsonObject {
                put("session_id", session.sessionId)
                put("assistant", assistant)
                put("agent", session.agent)
                put("source_kind", mark(session.sourceKind))
                put("is_subagent", session.isSubagent)
                put("guest", session.guest || session.origin == "guest" || session.space == "guest")
                put("archived", session.archived)
                put("read_only", readOnly || session.readOnlyReason != null)
                put("state", session.agentState.wire)
                put("starting", session.starting)
                put("pending_interactions", session.pendingInteractions)
                put("switching", session.switching || session.undelivered?.any {
                    it.state == "waiting" && it.reason == UndeliveredReason.SWITCH_PENDING
                } == true)
                put("local_sending", sending || session.compaction?.running == true)
                put("has_queued_messages", queued || session.ownQueued > 0 || session.undelivered?.any { it.state == "waiting" } == true)
                put("has_pending_input", session.pendingInput)
                session.capabilities?.let { caps -> put("capabilities", buildJsonObject {
                    put("send", caps.send)
                    put("rewind", caps.rewind)
                    put("rewind_code", caps.rewindCode)
                    put("edit_in_place", caps.editInPlace)
                }) }
            })
            put("item", buildJsonObject {
                put("id", item.id)
                put("role", item.role)
                put("kind", item.kind)
                put("has_images", hasImages || item.kind == "image")
                put("image_only", imageOnly || item.kind == "image" && item.text.isNullOrBlank())
                put("queued", item.queued == true)
                put("wake", item.wake == true)
                put("from", mark(item.from))
                put("injected", item.injected != null)
                put("source_kind", mark(item.source?.kind))
                put("before_compact", item.beforeCompact)
                put("retired_segment", item.retiredSegment)
                put("withdrawn", item.withdrawn)
            })
        }
        projectSnapshot(request("eligibility", input), project, strict = true) { reply ->
            val r = reply.jsonObject
            check(r.size == 7)
            val shown = r.flag("show_edit_action")
            val edit = r.flag("can_edit_in_place")
            val rewind = r.flag("can_rewind")
            val code = r.flag("can_rewind_code")
            val label = r.getValue("action_label").strictText()
            val reason = r.getValue("block_reason").takeUnless { it === JsonNull }?.strictText()
            val notice = r.getValue("confirm_notice").takeUnless { it === JsonNull }?.strictText()
            check(EditActionLabel.entries.any { it.wire == label })
            check(reason == null || EditBlockReason.entries.any { it.wire == reason })
            check(notice == null || RewindConfirmNotice.entries.any { it.wire == notice })
            when {
                shown != local.showEditAction || label != local.actionLabel.wire -> ProjectionRule.EditAction
                reason != local.blockReason?.wire -> ProjectionRule.EditBlock
                edit != local.canEditInPlace || rewind != local.canRewind || code != local.canRewindCode ||
                    notice != local.confirmNotice?.wire -> ProjectionRule.RewindRights
                else -> ProjectionRule.Match
            }
        }
    }

    fun view(items: List<Item>, feed: List<FeedItem>, tails: List<TailBranch>, selection: SelectedBranch?,
        branch: ConversationBranch?, local: BranchViewState) {
        val count = items.size + feed.size + tails.size + (branch?.items?.size ?: 0) + (branch?.feed?.size ?: 0)
        worker.submit(ProjectionKind.BranchView, count) {
            if (!bounded(items, feed, tails, selection, branch)) return@submit ProjectionRule.Unsupported
            val input = buildJsonObject {
                put("active_items", rows(items))
                put("active_feed", cards(feed))
                put("tail_branches", JsonArray(tails.map { tail -> buildJsonObject {
                    put("branch_id", tail.branchId)
                    put("anchor_item_id", tail.anchorItemId)
                } }))
                put("branch_payloads", buildJsonObject {
                    if (branch != null && selection != null) put(selection.branchId, buildJsonObject {
                        put("branch_id", branch.branchId)
                        put("version_index", branch.versionIndex)
                        put("anchor_item_id", branch.anchorItemId)
                        put("replaced_item_id", branch.replacedItemId)
                        put("superseded_by_item_id", branch.supersededByItemId)
                        put("items", rows(branch.items))
                        put("feed", cards(branch.feed))
                    })
                })
                if (selection != null) put("selected_branch", buildJsonObject {
                    put("group_id", selection.groupId)
                    put("branch_id", selection.branchId)
                })
            }
            projectSnapshot(request("branch_view", input), project, strict = true) { compareView(it.jsonObject, local) }
        }
    }

    private fun bounded(items: List<Item>, feed: List<FeedItem>, tails: List<TailBranch>, selection: SelectedBranch?,
        branch: ConversationBranch?): Boolean {
        // Cap nested versions independently: a limit on the number of rows alone is not a bound.
        var remaining = 262_144
        fun fits(value: String?): Boolean {
            val length = value?.length ?: 0
            remaining -= length
            return length <= 512 && remaining >= 0
        }
        var versions = MAX_PROJECTION_RECORDS
        for (item in items + branch?.items.orEmpty()) {
            if (!fits(item.id) || !fits(item.ts) || !fits(item.fold?.throughId)) return false
            val group = item.branchGroup ?: continue
            if (!fits(group.groupId) || !fits(group.anchorItemId) || group.versions.size > versions) return false
            versions -= group.versions.size
            if (group.versions.any { !fits(it.branchId) }) return false
        }
        return fits(selection?.branchId) && fits(selection?.groupId) && fits(branch?.branchId) && fits(branch?.anchorItemId) &&
            fits(branch?.replacedItemId) && fits(branch?.supersededByItemId) &&
            tails.all { fits(it.branchId) && fits(it.anchorItemId) } &&
            (feed + branch?.feed.orEmpty()).all { fits(it.id) && fits(it.at) && fits(it.afterItemId) }
    }

    private fun rows(items: List<Item>) = JsonArray(items.map { item -> buildJsonObject {
        put("id", item.id)
        put("ts", item.ts)
        item.fold?.let { put("fold", buildJsonObject { put("through_id", it.throughId) }) }
        item.branchGroup?.let { group -> put("branch_group", buildJsonObject {
            put("group_id", group.groupId)
            put("anchor_item_id", group.anchorItemId)
            put("current_index", group.currentIndex)
            put("total", group.total)
            put("versions", JsonArray(group.versions.map { version -> buildJsonObject {
                put("version_index", version.versionIndex)
                put("branch_id", version.branchId)
            } }))
        }) }
    } })

    private fun cards(feed: List<FeedItem>) = JsonArray(feed.map { card -> buildJsonObject {
        put("id", card.id)
        put("at", card.at)
        put("after_item_id", card.afterItemId)
    } })

    private fun compareView(r: JsonObject, local: BranchViewState): ProjectionRule {
        check(r.size == 7)
        val history = r.flag("viewing_history")
        val locked = r.flag("composer_read_only")
        val items = r.ids("visible_item_ids")
        val feed = r.ids("visible_feed_ids")
        val banner = r.getValue("banner").takeUnless { it === JsonNull }?.jsonObject?.let {
            check(it.size == 3)
            val total = it.positive("total")
            val index = it.positive("version_index")
            val back = it.positive("return_version_index")
            check(index <= total && back <= total)
            persona.core.domain.rewind.BranchBanner(index, total, back)
        }
        val switchers = r.getValue("switchers").jsonObject.mapValues { (_, value) ->
            val control = value.jsonObject
            check(control.size == 5)
            val index = control.positive("current_index")
            val total = control.positive("total")
            check(index <= total && control.flag("can_prev") == (index > 1) && control.flag("can_next") == (index < total))
            persona.core.domain.rewind.BranchSwitcher(control.getValue("group_id").strictText(), index, total, index > 1, index < total)
        }
        val tail = r.getValue("tail_disclosure").takeUnless { it === JsonNull }?.jsonObject?.let {
            val ids = it.ids("branch_ids")
            check(it.size == 2 && it.positive("count") == ids.size)
            persona.core.domain.rewind.TailDisclosure(ids.size, ids)
        }
        return when {
            history != local.viewingHistory || locked != local.composerReadOnly -> ProjectionRule.BranchSelection
            items != local.visibleItems.map { it.id } || feed != local.visibleFeed.map { it.id } -> ProjectionRule.BranchRows
            banner != local.banner || switchers != local.switchers || tail != local.tailDisclosure -> ProjectionRule.BranchControls
            else -> ProjectionRule.Match
        }
    }

    private fun request(operation: String, input: JsonObject) = buildJsonObject { put("operation", operation); put("input", input) }
    private fun mark(source: String?) = if (source.isNullOrEmpty()) "" else "marked"
    private fun JsonObject.ids(key: String) = getValue(key).jsonArray.map { it.strictText().also { id -> check(id.isNotBlank()) } }
    private fun JsonObject.positive(key: String) = getValue(key).jsonPrimitive.int.also { check(it > 0 && get(key) == JsonPrimitive(it)) }
    private fun JsonObject.flag(key: String) = when (getValue(key)) {
        JsonPrimitive(true) -> true
        JsonPrimitive(false) -> false
        else -> error("Expected a rewind flag")
    }
}
