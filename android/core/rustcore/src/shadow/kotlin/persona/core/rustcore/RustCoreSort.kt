package persona.core.rustcore

/** Only the separate observer jar can reach this Debug sort replay, even before shrinking. */
object RustCoreSort {
    fun project(input: String): String = NativeBridge.projectSort(input)
}
