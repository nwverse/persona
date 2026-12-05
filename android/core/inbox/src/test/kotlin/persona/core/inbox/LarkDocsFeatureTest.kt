package persona.core.inbox

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.LarkFeatures

/** A hub that reads Feishu documents through its own lark-cli (`lark_docs`, #22873), and the tree it answers with. */
class LarkDocsFeatureTest {
    private val docsOnly = LarkFeatures.of(setOf("client_ops", "lark_docs"))

    @Test fun documentsOpenInTheReaderOnAHubWithLarkDocs() {
        assertEquals(LarkNativeLink.Document("https://example.feishu.cn/docx/token"),
            larkNativeLink("https://example.feishu.cn/docx/token", docsOnly))
        // The feed is still the extension's.
        assertNull(larkNativeLink("https://example.feishu.cn/minutes/obcn123", docsOnly))
        assertNull(larkNativeLink("https://example.feishu.cn/docx/token", LarkFeatures.of(setOf("client_ops"))))
    }

    @Test fun aTableReadsAsItsCells() {
        val tree = Json.parseToJsonElement("""
            {"title":"T","content":{"type":"doc","content":[{"type":"table","content":[
              {"type":"tableRow","content":[{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"Head"}]}]}]},
              {"type":"tableRow","content":[{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"Cell"}]}]}]}
            ]}]}}
        """) as JsonObject
        val blocks = parseLarkDocument(tree).blocks
        assertEquals(listOf("paragraph" to "Head", "paragraph" to "Cell"), blocks.map { it.kind to it.text })
    }
}
