package persona.spacepro.platform

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class WorkspaceFileTypesTest {
    private val id = "a123456789abcdef0123456789abcdef"
    private val tag = "application/x-persona-pick-$id"
    private fun parse(vararg values: String) = WorkspaceFileTypes.from(arrayOf(*values)) { if (it == "pdf") "application/pdf" else null }

    @Test
    fun unfilteredChooserShowsAllDocumentsAndStripsItsPrivateTag() {
        assertEquals(WorkspaceFileTypes(id, listOf("*/*")), parse(tag))
        assertEquals(WorkspaceFileTypes(id, listOf("*/*")), parse("*/*", tag))
    }

    @Test
    fun acceptedMimeTypesAndExtensionsSurviveAndroidsCommaOrArrayRepresentation() {
        assertEquals(WorkspaceFileTypes(id, listOf("application/pdf", "image/*")), parse(".PDF,application/pdf", "IMAGE/*,$tag"))
        assertEquals(WorkspaceFileTypes(id, listOf("*/*")), parse(".unknown", "text/plain", tag))
    }

    @Test
    fun missingMalformedOrRepeatedInputTagsCannotOpenAChooser() {
        assertNull(parse("image/*"))
        assertNull(parse("application/x-persona-pick-123"))
        assertNull(parse("application/x-persona-pick-$id'"))
        assertNull(parse(tag, tag))
    }
}
