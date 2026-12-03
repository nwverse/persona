package persona.spacepro.ui

import android.content.res.AssetManager
import persona.spacepro.remote.HubWebAsset
import persona.spacepro.remote.HubWebAssets
import java.io.FileNotFoundException
import java.io.InputStream
import java.net.URLConnection

/** Stream the exact Vite output shipped in the APK, including workers and lazy-loaded chunks. */
internal class PackagedHubWeb(private val openFile: (String) -> InputStream?) : HubWebAssets {
    constructor(assets: AssetManager) : this({ name ->
        try {
            assets.open("hub-web/$name", AssetManager.ACCESS_STREAMING)
        } catch (_: FileNotFoundException) {
            null
        }
    })

    override fun open(path: String): HubWebAsset? {
        if (!path.startsWith('/') || path.startsWith("//") || '\\' in path ||
            path.any { it.code < 32 || it.code == 127 } || path.split('/').any { it == ".." || it == "." }
        ) return null
        val name = path.removePrefix("/")
        // The Hub serves its public share viewer on a separate public origin, even when those files exist in dist.
        if (name.split('/').any { it.startsWith('.') } || isReservedRoot(name.substringBefore('/'))) return null

        if (name.isNotEmpty() && !name.endsWith('/')) {
            openFile(name)?.let { return HubWebAsset(contentType(name), null, it) }
        }
        if (ASSET_DIRECTORIES.any(name::startsWith) || name.matches(ROOT_FILE)) return null
        val index = when {
            name == "admin" || name.startsWith("admin/") -> "admin/index.html"
            else -> "index.html"
        }
        return openFile(index)?.let { HubWebAsset("text/html; charset=utf-8", null, it) }
    }

    private fun contentType(name: String): String = when (name.substringAfterLast('.').lowercase()) {
        "js", "mjs" -> "text/javascript; charset=utf-8"
        "css" -> "text/css; charset=utf-8"
        "html" -> "text/html; charset=utf-8"
        "json", "map" -> "application/json"
        "webmanifest" -> "application/manifest+json"
        "wasm" -> "application/wasm"
        "woff" -> "font/woff"
        "woff2" -> "font/woff2"
        "svg" -> "image/svg+xml"
        "avif" -> "image/avif"
        else -> URLConnection.guessContentTypeFromName(name) ?: "application/octet-stream"
    }

    companion object {
        private val RESERVED = setOf("api", "ws", "share", "share-assets", "public-share", "__workspace", "_spacepro")
        private val ASSET_DIRECTORIES = listOf("assets/", "pake/", "admin/assets/")
        private val ROOT_FILE = Regex("""[^/]+\.[A-Za-z0-9]{1,12}""")

        fun isReservedRoot(pathSegment: String?): Boolean = pathSegment in RESERVED
    }
}
