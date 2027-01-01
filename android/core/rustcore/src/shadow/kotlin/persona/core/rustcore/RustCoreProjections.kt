package persona.core.rustcore

/** Only the separate observer jar can reach these debug/test JNI exports from the data layer. */
object RustCoreProjections {
    fun needsYou(input: String): String = NativeBridge.projectNeedsYou(input)
    fun sessionSearch(input: String): String = NativeBridge.projectSessionSearch(input)
    fun inbox(input: String): String = NativeBridge.projectInbox(input)
}
