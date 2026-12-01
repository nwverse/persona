package persona.core.domain.navigation

import persona.core.contracts.api.SIDEBAR_GROUPS_MAX
import persona.core.contracts.api.SIDEBAR_GROUP_TITLE_MAX
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.api.clampSidebarTitleCodePoints
import persona.core.contracts.api.isExtensionSidebarPage
import persona.core.contracts.api.isValidSidebarGroupId
import kotlin.random.Random

/**
 * How many extension pages stay in the main sidebar list by default before later ones wait under More
 * (matching `EXTENSION_CAP` in `web/src/lib/sidebar-pages.ts`).
 */
const val SIDEBAR_EXTENSION_CAP = 3

/** The page that is never hidden or moved out of the default Pages group (`LOCKED` in Web). */
const val SIDEBAR_LOCKED_PAGE = "settings"

/**
 * Returns [keys] in the user's [order]. Any key absent from [order] (a newly added page or extension) is inserted
 * immediately before the first subsequent default key already present in [order], so new extensions land before
 * Settings as they would by default (`ordered` in `web/src/lib/sidebar-pages.ts`).
 */
fun orderedSidebarPages(keys: List<String>, order: List<String>): List<String> {
    val present = keys.toSet()
    val out = mutableListOf<String>()
    val seenOrder = LinkedHashSet<String>()
    for (k in order) {
        if (k in present && seenOrder.add(k)) out.add(k)
    }
    val known = out.toSet()
    keys.forEachIndexed { index, key ->
        if (key in known) return@forEachIndexed
        val next = keys.subList(index + 1, keys.size).firstOrNull { it in known }
        val targetIndex = if (next == null) out.size else out.indexOf(next)
        out.add(targetIndex, key)
    }
    return out
}

/**
 * Computes which [keys] remain visible in the main sidebar list vs waiting under More (`inList` in Web):
 * Settings is always included; explicit `hidden` / `shown` choices override defaults; undecided built-in pages stay
 * shown; undecided extension pages stay shown until [SIDEBAR_EXTENSION_CAP] extension pages are in the list.
 */
fun inSidebarList(keys: List<String>, prefs: SidebarPrefs): Set<String> {
    val shown = prefs.shown.toSet()
    val hidden = prefs.hidden.toSet()
    var extensions = keys.count { isExtensionSidebarPage(it) && it in shown && it !in hidden }
    val out = LinkedHashSet<String>()
    for (k in keys) {
        when {
            k == SIDEBAR_LOCKED_PAGE -> out.add(k)
            k in hidden -> Unit
            k in shown -> out.add(k)
            !isExtensionSidebarPage(k) -> out.add(k)
            extensions < SIDEBAR_EXTENSION_CAP -> {
                out.add(k)
                extensions++
            }
        }
    }
    return out
}

/** Split of pages into the main sidebar list and what waits under More, both in user order. */
data class ArrangedSidebarPages<T>(
    val shown: List<T>,
    val more: List<T>,
)

fun <T> arrangeSidebarPages(
    pages: List<T>,
    prefs: SidebarPrefs,
    keyOf: (T) -> String,
): ArrangedSidebarPages<T> {
    val byKey = LinkedHashMap<String, T>(pages.size)
    val defaultKeys = ArrayList<String>(pages.size)
    for (page in pages) {
        val key = keyOf(page)
        if (byKey.putIfAbsent(key, page) == null) defaultKeys.add(key)
    }
    val orderedKeys = orderedSidebarPages(defaultKeys, prefs.order)
    val listed = inSidebarList(orderedKeys, prefs)
    val shown = ArrayList<T>(orderedKeys.size)
    val more = ArrayList<T>()
    for (key in orderedKeys) {
        val page = byKey[key] ?: continue
        if (key in listed) shown.add(page) else more.add(page)
    }
    return ArrangedSidebarPages(shown = shown, more = more)
}

/**
 * Computes the sidebar groups in display order (`pageGroups` in `web/src/lib/sidebar-pages.ts`):
 * - `""` (built-in Pages) is always present;
 * - User groups (`u:*`) survive even when empty until removed;
 * - Extension-declared groups appear when at least one current page declares them and they are not in `removed`;
 * - Saved `prefs.groups` controls order and optional renamed titles; newly discovered groups append at the end.
 */
fun <T> sidebarPageGroups(
    pages: List<T>,
    prefs: SidebarPrefs,
    groupOf: (T) -> SidebarPageGroup?,
): List<SidebarPageGroup> {
    val declared = LinkedHashMap<String, String>()
    for (page in pages) {
        val g = groupOf(page) ?: continue
        if (g.id.isNotEmpty() && g.id !in declared) {
            declared[g.id] = g.title.orEmpty()
        }
    }
    val removed = prefs.removed.toSet()
    val out = mutableListOf<SidebarPageGroup>()
    val seen = LinkedHashSet<String>()

    fun addGroup(id: String, title: String?) {
        if (!seen.add(id)) return
        if (id.isNotEmpty() && !id.startsWith("u:") && (id in removed || id !in declared)) return
        if (id.startsWith("u:") && title.isNullOrEmpty()) return
        out.add(SidebarPageGroup(id, title?.takeIf { it.isNotEmpty() }))
    }

    if (prefs.groups.none { it.id == "" }) addGroup("", null)
    for (g in prefs.groups) {
        addGroup(g.id, g.title ?: declared[g.id])
    }
    for ((id, title) in declared) {
        addGroup(id, title)
    }
    return out
}

/** Resolves which group id owns a page (`groupOf` in `web/src/lib/sidebar-pages.ts`); Settings always stays in `""`. */
fun sidebarGroupForPage(
    key: String,
    declaredGroupId: String?,
    prefs: SidebarPrefs,
    validGroupIds: Set<String>,
): String {
    if (key == SIDEBAR_LOCKED_PAGE) return ""
    val assigned = prefs.assign[key]
    if (assigned != null && assigned in validGroupIds) return assigned
    return if (!declaredGroupId.isNullOrEmpty() && declaredGroupId in validGroupIds) declaredGroupId else ""
}

/** One rendered group section in the sidebar or organizer. */
data class SidebarPageSection<T>(
    val id: String,
    val title: String?,
    val pages: List<T>,
)

/** Full sidebar arrangement: grouped visible sections plus folded More pages. */
data class ArrangedSidebarSections<T>(
    val sections: List<SidebarPageSection<T>>,
    val more: List<T>,
)

fun <T> arrangeSidebarSections(
    pages: List<T>,
    prefs: SidebarPrefs,
    keyOf: (T) -> String,
    groupOf: (T) -> SidebarPageGroup?,
): ArrangedSidebarSections<T> {
    val arranged = arrangeSidebarPages(pages, prefs, keyOf)
    val groups = sidebarPageGroups(pages, prefs, groupOf)
    val validIds = groups.mapTo(LinkedHashSet()) { it.id }
    val buckets = LinkedHashMap<String, MutableList<T>>(groups.size).apply {
        groups.forEach { put(it.id, mutableListOf()) }
    }
    for (page in arranged.shown) {
        val groupId = sidebarGroupForPage(keyOf(page), groupOf(page)?.id, prefs, validIds)
        buckets.getOrPut(groupId) { mutableListOf() }.add(page)
    }
    val sections = groups.map { group ->
        SidebarPageSection(
            id = group.id,
            title = group.title,
            pages = buckets[group.id].orEmpty(),
        )
    }
    return ArrangedSidebarSections(sections = sections, more = arranged.more)
}

/** Generates a valid user group id matching `u:[a-z0-9]{1,16}` (`server/internal/assistant/navigation.go`). */
fun generateSidebarUserGroupId(
    timeMillis: Long = System.currentTimeMillis(),
    randomSeed: Int = Random.nextInt(1296),
): String {
    val ts = (timeMillis.coerceAtLeast(0L)).toString(36).takeLast(12)
    val suffix = (randomSeed and 0x7fffffff).toString(36).padStart(2, '0').takeLast(2)
    return "u:$ts$suffix"
}

/** Moves [key] between main list (`shown = true`) and More (`shown = false`). Settings is locked and ignored. */
fun SidebarPrefs.withSidebarPageShown(key: String, shown: Boolean): SidebarPrefs {
    if (key == SIDEBAR_LOCKED_PAGE) return this
    return copy(
        shown = if (shown) this.shown.filterNot { it == key } + key else this.shown.filterNot { it == key },
        hidden = if (shown) hidden.filterNot { it == key } else hidden.filterNot { it == key } + key,
    )
}

/** Writes the full page order list. */
fun SidebarPrefs.withSidebarPageOrder(keys: List<String>): SidebarPrefs = copy(order = keys.toList())

/** Moves [key] by [delta] (-1 up, +1 down) within [keys]. */
fun SidebarPrefs.withSidebarPageMoved(keys: List<String>, key: String, delta: Int): SidebarPrefs {
    val i = keys.indexOf(key)
    val j = i + delta
    if (i < 0 || j !in keys.indices) return this
    val next = keys.toMutableList()
    next[i] = next[j].also { next[j] = next[i] }
    return withSidebarPageOrder(next)
}

/** Swaps [key] with its adjacent sibling in [groupKeys], updating the full [allKeys] order (matching Web). */
fun SidebarPrefs.withSidebarPageMovedInGroup(
    allKeys: List<String>,
    groupKeys: List<String>,
    key: String,
    delta: Int,
): SidebarPrefs {
    val pos = groupKeys.indexOf(key)
    val other = groupKeys.getOrNull(pos + delta) ?: return this
    val i = allKeys.indexOf(key)
    val j = allKeys.indexOf(other)
    if (i < 0 || j < 0) return this
    val next = allKeys.toMutableList()
    next[i] = next[j].also { next[j] = next[i] }
    return withSidebarPageOrder(next)
}

private fun SidebarPrefs.listedGroups(currentGroupIds: List<String>): List<SidebarPageGroup> =
    currentGroupIds.map { id -> groups.firstOrNull { it.id == id } ?: SidebarPageGroup(id) }

/** Creates a user-owned group at the end of [currentGroupIds]; returns null if title is blank or cap reached. */
fun SidebarPrefs.withSidebarGroupAdded(
    currentGroupIds: List<String>,
    title: String,
    idGenerator: () -> String = ::generateSidebarUserGroupId,
): Pair<SidebarPrefs, String>? {
    val trimmed = clampSidebarTitleCodePoints(title.trim(), SIDEBAR_GROUP_TITLE_MAX)
    if (trimmed.isEmpty()) return null
    val existing = listedGroups(currentGroupIds)
    if (existing.size >= SIDEBAR_GROUPS_MAX) return null
    var id = idGenerator()
    var attempts = 0
    while (existing.any { it.id == id } && attempts < 8) {
        id = generateSidebarUserGroupId(System.currentTimeMillis() + attempts + 1, Random.nextInt(1296))
        attempts++
    }
    if (!isValidSidebarGroupId(id) || !id.startsWith("u:")) return null
    return copy(groups = existing + SidebarPageGroup(id, trimmed)) to id
}

/** Renames group [groupId] (blank restores default name for non-user groups; user groups require a name). */
fun SidebarPrefs.withSidebarGroupRenamed(
    currentGroupIds: List<String>,
    groupId: String,
    title: String,
): SidebarPrefs {
    val trimmed = clampSidebarTitleCodePoints(title.trim(), SIDEBAR_GROUP_TITLE_MAX)
    if (groupId.startsWith("u:") && trimmed.isEmpty()) return this
    val updated = listedGroups(currentGroupIds).map { g ->
        if (g.id == groupId) SidebarPageGroup(groupId, trimmed.takeIf { it.isNotEmpty() }) else g
    }
    return copy(groups = updated)
}

/** Moves group [groupId] by [delta] (-1 up, +1 down). */
fun SidebarPrefs.withSidebarGroupMoved(
    currentGroupIds: List<String>,
    groupId: String,
    delta: Int,
): SidebarPrefs {
    val list = listedGroups(currentGroupIds).toMutableList()
    val i = list.indexOfFirst { it.id == groupId }
    val j = i + delta
    if (i < 0 || j !in list.indices) return this
    list[i] = list[j].also { list[j] = list[i] }
    return copy(groups = list)
}

/** Removes group [groupId] (built-in `""` cannot be removed); extension groups are recorded in `removed`. */
fun SidebarPrefs.withSidebarGroupRemoved(groupId: String): SidebarPrefs {
    if (groupId.isEmpty()) return this
    val nextAssign = assign.filterValues { it != groupId }
    val nextGroups = groups.filterNot { it.id == groupId }
    val nextRemoved = if (groupId.startsWith("u:")) removed else removed.filterNot { it == groupId } + groupId
    return copy(groups = nextGroups, assign = nextAssign, removed = nextRemoved)
}

/** Assigns page [key] to [groupId] (`""` for Pages); Settings always stays in Pages. */
fun SidebarPrefs.withSidebarPageGroup(key: String, groupId: String): SidebarPrefs {
    if (key == SIDEBAR_LOCKED_PAGE) return this
    return copy(assign = assign + (key to groupId))
}
