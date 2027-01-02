package persona.buildlogic

import java.io.File
import java.nio.file.Files
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ParallelLintAnalysisTest {
    @Test fun partitionFilesBalancesByByteSizeDisjointlyAndDeterministically() {
        val temp = Files.createTempDirectory("parallel-lint-partition").toFile()
        try {
            val files = (1..10).map { i ->
                File(temp, "File%02d.kt".format(i)).apply {
                    writeBytes(ByteArray(i * 100) { 'a'.code.toByte() })
                }
            }
            val shards = ParallelLintSharding.partitionFiles(files, 3)
            assertEquals(3, shards.size)
            val flattened = shards.flatten()
            assertEquals(files.map { it.canonicalFile }.sortedBy(File::getPath), flattened.sortedBy(File::getPath))
            assertEquals(flattened.size, flattened.toSet().size)
            val loads = shards.map { bucket -> bucket.sumOf { it.length() } }
            assertTrue("Expected balanced byte loads, got $loads", loads.max() - loads.min() <= 200)
        } finally {
            temp.deleteRecursively()
        }
    }

    @Test fun discoverVariantSourceFilesReadsMainAndUnitTestProviders() {
        val temp = Files.createTempDirectory("parallel-lint-discover").toFile()
        try {
            val mainDir = File(temp, "src/main/kotlin/pkg").apply { mkdirs() }
            val testDir = File(temp, "src/test/kotlin/pkg").apply { mkdirs() }
            val a = File(mainDir, "A.kt").apply { writeText("class A") }
            val b = File(mainDir, "B.java").apply { writeText("class B {}") }
            File(mainDir, "ignored.txt").writeText("ignored")
            val t = File(testDir, "ATest.kt").apply { writeText("class ATest") }

            val variantXml = File(temp, "debug.xml").apply {
                writeText(
                    """
                    <variant name="debug">
                      <sourceProviders>
                        <sourceProvider javaDirectories="src/main/kotlin"/>
                      </sourceProviders>
                      <testSourceProviders>
                        <sourceProvider javaDirectories="src/test/kotlin" unitTest="true"/>
                      </testSourceProviders>
                    </variant>
                    """.trimIndent(),
                )
            }

            assertEquals(
                listOf(a.canonicalFile, b.canonicalFile).sortedBy(File::getPath),
                ParallelLintSharding.discoverVariantSourceFiles(temp, variantXml, "main"),
            )
            assertEquals(
                listOf(t.canonicalFile),
                ParallelLintSharding.discoverVariantSourceFiles(temp, variantXml, "unitTest"),
            )
        } finally {
            temp.deleteRecursively()
        }
    }

    @Test fun mergeIncidentXmlFilesDeduplicatesAndSortsDeterministically() {
        val temp = Files.createTempDirectory("parallel-lint-merge-inc").toFile()
        try {
            val s0 = File(temp, "s0.xml").apply {
                writeText(
                    """<?xml version="1.0" encoding="UTF-8"?>
                    <incidents format="6" by="lint 9.5.0" type="incidents">
                        <incident id="UseKtx" severity="warning" message="msg1">
                            <location file="B.kt" line="10" column="5"/>
                        </incident>
                        <incident id="Shared" severity="warning" message="dup">
                            <location file="S.kt" line="1" column="1"/>
                        </incident>
                        <incident id="DoubleInOneFile" severity="warning" message="same-loc">
                            <location file="B.kt" line="9" column="4"/>
                        </incident>
                        <incident id="DoubleInOneFile" severity="warning" message="same-loc">
                            <location file="B.kt" line="9" column="4"/>
                        </incident>
                    </incidents>
                    """.trimIndent(),
                )
            }
            val s1 = File(temp, "s1.xml").apply {
                writeText(
                    """<?xml version="1.0" encoding="UTF-8"?>
                    <incidents format="6" by="lint 9.5.0" type="incidents">
                        <incident id="Shared" severity="warning" message="dup">
                            <location file="S.kt" line="1" column="1"/>
                        </incident>
                        <incident id="Api" severity="error" message="msg2">
                            <location file="A.kt" line="2" column="3"/>
                        </incident>
                    </incidents>
                    """.trimIndent(),
                )
            }
            val out = File(temp, "merged.xml")
            ParallelLintSharding.mergeIncidentXmlFiles(listOf(s0, s1), out)
            val text = out.readText()
            assertEquals(1, Regex("""id="Shared"""").findAll(text).count())
            assertEquals(2, Regex("""id="DoubleInOneFile"""").findAll(text).count())
            assertEquals(1, Regex("""id="UseKtx"""").findAll(text).count())
            assertEquals(1, Regex("""id="Api"""").findAll(text).count())
        } finally {
            temp.deleteRecursively()
        }
    }

    @Test fun mergePartialXmlFilesReindexesIndexedMapsAndPreservesEntries() {
        val temp = Files.createTempDirectory("parallel-lint-merge-partial").toFile()
        try {
            val p0 = File(temp, "p0.xml").apply {
                writeText(
                    """<?xml version="1.0" encoding="UTF-8"?>
                    <incidents format="6" by="lint 9.5.0" type="partial_results">
                        <map id="UnsafeImplicitIntentLaunch">
                            <map id="actionsSent">
                                <map id="android.intent.action.VIEW">
                                    <location id="0" file="A.kt" line="10" column="1"/>
                                </map>
                            </map>
                        </map>
                    </incidents>
                    """.trimIndent(),
                )
            }
            val p1 = File(temp, "p1.xml").apply {
                writeText(
                    """<?xml version="1.0" encoding="UTF-8"?>
                    <incidents format="6" by="lint 9.5.0" type="partial_results">
                        <map id="UnsafeImplicitIntentLaunch">
                            <map id="actionsSent">
                                <map id="android.intent.action.VIEW">
                                    <location id="0" file="B.kt" line="20" column="2"/>
                                </map>
                            </map>
                        </map>
                    </incidents>
                    """.trimIndent(),
                )
            }
            val out = File(temp, "merged-partial.xml")
            ParallelLintSharding.mergePartialXmlFiles(listOf(p0, p1), out, emptyList())
            val text = out.readText()
            assertTrue("Expected A.kt location", text.contains("""file="A.kt""""))
            assertTrue("Expected B.kt location", text.contains("""file="B.kt""""))
            assertTrue("Expected reindexed id=0", text.contains("""id="0""""))
            assertTrue("Expected reindexed id=1", text.contains("""id="1""""))
        } finally {
            temp.deleteRecursively()
        }
    }

    @Test fun shardMainPreservesResourceFoldersAcrossNonZeroShards() {
        val src = ParallelLintSharding::class.java
            .getResourceAsStream("/persona/buildlogic/ParallelLintShardMain.java")
            ?.bufferedReader()
            ?.use { it.readText() }
            ?: error("Missing ParallelLintShardMain.java resource")
        assertTrue("Non-zero shards must not strip getResourceFolders()", !src.contains("getResourceFolders()"))
        assertTrue("Non-zero shards must not strip getGeneratedResourceFolders()", !src.contains("getGeneratedResourceFolders()"))
        assertTrue("Non-zero shards must not strip getAssetFolders()", !src.contains("getAssetFolders()"))
    }
}
