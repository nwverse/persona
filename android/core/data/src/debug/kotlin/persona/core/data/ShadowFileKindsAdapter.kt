package persona.core.data

import java.lang.ref.WeakReference
import java.util.concurrent.atomic.AtomicReferenceArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.rustcore.RustCoreProjections

/** Compare the actual symbol, not preview support, MIME, color or thumbnail availability. */
internal class ShadowFileKindsAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::fileKinds,
) {
    private class Sample(name: String, val icon: String) : WeakReference<String>(name)
    private val recent = AtomicReferenceArray<Sample>(32)

    fun sample(name: String, attachment: Boolean, icon: String) {
        // Suppress recompositions without retaining a path, or sharing samples between the two readers.
        val slot = (System.identityHashCode(name) and 15) + if (attachment) 16 else 0
        val prior = recent.get(slot)
        if (prior?.get() === name && prior.icon == icon) return
        recent.set(slot, Sample(name, icon))
        observe(name, attachment, icon)
    }

    fun observe(name: String, attachment: Boolean, icon: String) =
        worker.submit(if (attachment) ProjectionKind.AttachmentIcon else ProjectionKind.FilesIcon, 1) {
            // Folders have no native kind. The readers also disagree on Windows separators,
            // trimmed archive suffixes, and a leading dot as the only extension separator.
            if (name.length > 8192 || name.endsWith('/') || '\\' in name || name != name.trim()) return@submit ProjectionRule.Unsupported
            val leaf = name.substringAfterLast('/')
            val dot = leaf.lastIndexOf('.')
            if (leaf != leaf.trim() || leaf.lowercase() in bareCompounds) return@submit ProjectionRule.Unsupported
            val ext = leaf.substringAfterLast('.', "")
            if (ext.any { it.code > 127 }) return@submit ProjectionRule.Unsupported
            val suffix = ext.lowercase()
            // The browser checks for a stem before treating .zip as an archive. Its other
            // extension tests (including .png), and the chip's, don't make this distinction.
            val mapped = suffix in common || if (attachment) suffix in chip else
                suffix in browser || (dot > 0 && suffix in archives)
            if (dot == 0 && mapped) return@submit ProjectionRule.Unsupported
            val request = buildJsonObject { put("name", name) }
            projectSnapshot(request, project, strict = true) { result ->
                val row = result.jsonObject
                check(row.keys == setOf("kind", "color"))
                val kind = row.getValue("kind").strictText()
                check(kind in colors && row["color"] == (colors[kind]?.let(::JsonPrimitive) ?: JsonNull))
                // Most shared kinds cover more suffixes than either Android reader. Gate on the
                // INPUT, never on whether the returned local icon happens to equal our prediction.
                if (kind != "other" && !mapped) return@projectSnapshot ProjectionRule.Unsupported
                val slot = when (kind) {
                    "pdf", "document", "sheet" -> "file-text"
                    "image" -> "image"
                    "webPage", "script", "data", "database", "code" -> "code"
                    "archive" -> "archive"
                    "other" -> "file"
                    // Neither reader distinguishes these from an ordinary file.
                    else -> return@projectSnapshot ProjectionRule.Unsupported
                }
                if (slot == icon) ProjectionRule.Match else ProjectionRule.FileIcon
            }
        }

    private companion object {
        val colors = mapOf("pdf" to "red", "document" to "indigo", "slides" to "orange", "sheet" to "green",
            "image" to "teal", "video" to "purple", "audio" to "pink", "archive" to null, "font" to null,
            "webPage" to null, "script" to null, "data" to null, "database" to null, "code" to null, "other" to null)
        val bareCompounds = setOf(".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst")
        val common = setOf("md", "txt", "pdf", "png", "jpg", "jpeg", "gif", "webp", "heic", "bmp", "svg",
            "kt", "kts", "java", "go", "rs", "swift", "ts", "tsx", "js", "jsx", "py", "rb", "c", "h", "cpp", "sh",
            "json", "yaml", "yml", "toml", "xml", "html", "css", "sql", "gradle")
        val chip = setOf("heif", "avif", "ico", "log", "csv")
        val browser = setOf("markdown", "mdx", "rtf", "m", "zsh", "plist")
        val archives = setOf("zip", "tar", "tgz", "tbz2", "tbz", "txz", "tzst", "7z", "rar", "gz", "bz2", "xz", "zst")
    }
}
