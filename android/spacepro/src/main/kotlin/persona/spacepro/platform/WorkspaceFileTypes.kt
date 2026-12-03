package persona.spacepro.platform

/** Separates the top document's one-use input tag from the file types shown by DocumentsUI. */
internal data class WorkspaceFileTypes(val inputId: String, val mimeTypes: List<String>) {
    companion object {
        private const val PREFIX = "application/x-persona-pick-"
        private val inputId = Regex("[a-f0-9]{32}")
        private val mime = Regex("[a-z0-9!#$&^_.+\\-]+/(?:[a-z0-9!#$&^_.+\\-]+|\\*)")

        fun from(acceptTypes: Array<String>, extensionType: (String) -> String?): WorkspaceFileTypes? {
            val types = acceptTypes.flatMap { it.split(',') }.map { it.trim().lowercase() }.filter { it.isNotEmpty() }
            val tags = types.filter { it.startsWith(PREFIX) }
            val id = tags.singleOrNull()?.removePrefix(PREFIX)?.takeIf(inputId::matches) ?: return null
            val mimeTypes = types.filterNot { it.startsWith(PREFIX) }.map { type ->
                when {
                    type.startsWith('.') -> extensionType(type.drop(1)) ?: "*/*"
                    mime.matches(type) -> type
                    else -> "*/*"
                }
            }.distinct()
            return WorkspaceFileTypes(id, if (mimeTypes.isEmpty() || "*/*" in mimeTypes) listOf("*/*") else mimeTypes)
        }
    }
}
