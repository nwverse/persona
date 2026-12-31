package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.painter.Painter
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.unit.Dp
import coil3.Image
import coil3.SingletonImageLoader
import coil3.compose.asPainter
import coil3.memory.MemoryCache
import coil3.request.ImageRequest
import coil3.request.SuccessResult
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.ensureActive
import persona.core.contracts.api.MessagingSourceID
import persona.core.contracts.api.PeopleLookupStore
import persona.core.contracts.api.ResolvedPerson
import persona.core.designsystem.PersonCircleAvatar
import persona.core.inbox.AuthenticatedLarkImage
import persona.core.inbox.larkAvatar

/**
 * Conversation-level host for `people_lookup`: pairs the pairing-scoped [PeopleLookupStore] with
 * card presentation and messaging-chat navigation so inline person pills work across replies
 * without threading extra parameters through every block composable.
 */
@Stable
internal class PeopleLookupHost(
    val store: PeopleLookupStore,
    val onOpenPerson: (ResolvedPerson) -> Unit,
    val canOpenMessagingSource: (MessagingSourceID) -> Boolean = { false },
    val onOpenChatConversation: ((messagingSource: MessagingSourceID, conversationId: String) -> Unit)? = null,
)

internal val LocalPeopleLookupHost = staticCompositionLocalOf<PeopleLookupHost?> { null }

/**
 * Coalesced in-memory loader for authenticated `/api/v1/avatars/...` person images, mirroring
 * `LarkAvatarLoads` in `feature:inbox` so repeated pills for the same person share one Hub fetch
 * and failed loads back off briefly without hammering the hub while scrolling.
 */
internal class PersonAvatarLoads<T : Any>(
    private val scope: CoroutineScope,
    private val retryAfterMillis: Long = 60_000L,
    private val now: () -> Long = System::currentTimeMillis,
) {
    private val running = HashMap<String, Deferred<T?>>()
    private val failed = HashMap<String, Long>()

    suspend fun get(image: AuthenticatedLarkImage, decode: suspend (ByteArray) -> T?): T? {
        val key = image.cacheKey
        val load = synchronized(this) {
            failed[key]?.let { at -> if (now() - at < retryAfterMillis) return null else failed.remove(key) }
            running[key] ?: scope.async(start = CoroutineStart.LAZY) {
                var result: T? = null
                try {
                    result = try {
                        decode(image.read())
                    } catch (e: Exception) {
                        if (e is CancellationException) ensureActive()
                        null
                    }
                    result
                } finally {
                    synchronized(this@PersonAvatarLoads) {
                        running.remove(key)
                        if (result == null) failed[key] = now()
                    }
                }
            }.also { running[key] = it }
        }
        load.start()
        return load.await()
    }
}

private val personAvatarLoads = PersonAvatarLoads<Image>(CoroutineScope(SupervisorJob() + Dispatchers.IO))

/** Whether [avatarUrl] is a safe hub-relative `/api/v1/avatars/...` path. */
internal fun isSafeHubAvatarPath(avatarUrl: String?): Boolean {
    val trimmed = avatarUrl?.trim() ?: return false
    return trimmed.startsWith("/api/v1/avatars/") && !trimmed.startsWith("//") && '#' !in trimmed
}

/**
 * Loads a hub-proxied `/api/v1/avatars/...` image through [store] (authenticated via OkHttp, never
 * handing credentials to Coil) and returns a [Painter] once decoded, or null while loading / on failure.
 */
@Composable
internal fun rememberPersonAvatarPainter(
    avatarUrl: String?,
    store: PeopleLookupStore?,
    size: Dp,
): Painter? {
    val safePath = avatarUrl?.trim()?.takeIf(::isSafeHubAvatarPath)
    if (safePath == null || store == null) return null
    val context = LocalContext.current.applicationContext
    val pixels = with(LocalDensity.current) { size.roundToPx().coerceAtLeast(1) }
    val sizedImage = remember(store.scopeKey, safePath, pixels) {
        larkAvatar(safePath, "people:${store.scopeKey}", pixels, store::loadAvatar)
    }
    val key = sizedImage?.cacheKey
    val picture = remember(key) {
        mutableStateOf(key?.let { SingletonImageLoader.get(context).memoryCache?.get(MemoryCache.Key(it))?.image?.asPainter(context) })
    }
    LaunchedEffect(key) {
        if (sizedImage == null || picture.value != null) return@LaunchedEffect
        picture.value = personAvatarLoads.get(sizedImage) { bytes ->
            val request = ImageRequest.Builder(context)
                .data(bytes)
                .memoryCacheKey(sizedImage.cacheKey)
                .size(pixels)
                .build()
            (SingletonImageLoader.get(context).execute(request) as? SuccessResult)?.image
        }?.asPainter(context)
    }
    return picture.value
}

/** Circular person avatar backed by Hub `/api/v1/avatars/...` with deterministic monogram fallback. */
@Composable
internal fun PersonLookupAvatar(
    name: String,
    avatarUrl: String?,
    store: PeopleLookupStore?,
    size: Dp,
    modifier: Modifier = Modifier,
) {
    val painter = rememberPersonAvatarPainter(avatarUrl = avatarUrl, store = store, size = size)
    PersonCircleAvatar(name = name, size = size, modifier = modifier, image = painter)
}
