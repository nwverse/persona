package persona.buildlogic

import java.nio.file.Files
import org.gradle.api.Project
import org.gradle.api.tasks.testing.Test
import org.gradle.api.tasks.util.PatternSet
import org.gradle.testfixtures.ProjectBuilder
import org.jetbrains.kotlin.gradle.dsl.HasConfigurableKotlinCompilerOptions
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test as JUnitTest

class DebugUnitTestShardsAndCompilerTuningTest {
    private fun projectWithProperties(properties: Map<String, String> = emptyMap()): Project {
        val dir = Files.createTempDirectory("persona-shards-tuning-").toFile()
        dir.deleteOnExit()
        if (properties.isNotEmpty()) {
            dir.resolve("gradle.properties").writeText(
                properties.entries.joinToString("\n") { (k, v) -> "$k=$v" } + "\n",
            )
        }
        return ProjectBuilder.builder().withProjectDir(dir).build()
    }

    @JUnitTest fun shotsSubShardsAndCoreAreStrictlyDisjointAndExhaustive() {
        val project = projectWithProperties()
        // Register tasks without triggering afterEvaluate (which looks up AndroidUnitTest from AGP).
        project.registerDebugUnitTestShotsShards(shotsShardAPrefixes = ('D'..'M').toList())

        val shotsA = project.tasks.named("testDebugUnitTestShotsA", Test::class.java).get()
        val shotsB = project.tasks.named("testDebugUnitTestShotsB", Test::class.java).get()
        val core = project.tasks.named("testDebugUnitTestCore", Test::class.java).get()
        val shotsAll = project.tasks.named("testDebugUnitTestShots", Test::class.java).get()

        // Create a synthetic compiled-classes tree covering A-Z, lowercase, underscore, nested classes, subpackages,
        // and non-Shots Core classes.
        val classesRoot = Files.createTempDirectory("persona-synthetic-classes-").toFile()
        classesRoot.deleteOnExit()
        val syntheticRelPaths = listOf(
            "persona/feature/settings/AboutBuildCommitShotsTest.class",
            "persona/feature/settings/ConnectShotsTest.class",
            "persona/feature/settings/DashboardsWatchShotsTest.class",
            "persona/feature/settings/DashboardsWatchShotsTest\$Nested.class",
            "persona/feature/settings/ExtensionShowcaseShotsTest.class",
            "persona/feature/settings/HubTunnelShotsTest.class",
            "persona/feature/settings/ManagersShotsTest.class",
            "persona/feature/settings/NotificationGroupShotsTest.class",
            "persona/feature/settings/SettingsCoreShotsTest.class",
            "persona/feature/settings/ZebraShotsTest.class",
            "persona/feature/settings/sub/DeepShotsTest.class",
            "persona/feature/settings/sub/lowerShotsTest.class",
            "persona/feature/settings/_LeadingUnderscoreShotsTest.class",
            "persona/feature/settings/SettingsStateTest.class",
            "persona/feature/settings/DomainRulesTest.class",
            "persona/feature/settings/sub/HelperTest.class",
        )
        for (rel in syntheticRelPaths) {
            val file = classesRoot.resolve(rel)
            file.parentFile.mkdirs()
            file.writeBytes(byteArrayOf(0))
        }

        fun matched(task: Test): Set<String> {
            val patternSet = PatternSet().include(task.includes).exclude(task.excludes)
            return project.fileTree(classesRoot).matching(patternSet).files
                .map { it.relativeTo(classesRoot).invariantSeparatorsPath }
                .toSet()
        }

        val setA = matched(shotsA)
        val setB = matched(shotsB)
        val setCore = matched(core)
        val setShotsAll = matched(shotsAll)
        val universe = syntheticRelPaths.toSet()

        // ShotsA and ShotsB are pairwise disjoint and their union equals Shots.
        assertTrue("ShotsA and ShotsB must not overlap", (setA intersect setB).isEmpty())
        assertEquals("ShotsA U ShotsB must equal Shots", setShotsAll, setA union setB)

        // ShotsA, ShotsB, and Core are pairwise disjoint and their union equals 100% of compiled classes.
        assertTrue("ShotsA and Core must not overlap", (setA intersect setCore).isEmpty())
        assertTrue("ShotsB and Core must not overlap", (setB intersect setCore).isEmpty())
        assertEquals("ShotsA U ShotsB U Core must equal all classes", universe, setA union setB union setCore)

        // Spot-check boundary assignments including nested, subpackage, lowercase, and underscore edge cases.
        assertTrue("persona/feature/settings/DashboardsWatchShotsTest.class" in setA)
        assertTrue("persona/feature/settings/DashboardsWatchShotsTest\$Nested.class" in setA)
        assertTrue("persona/feature/settings/ManagersShotsTest.class" in setA)
        assertTrue("persona/feature/settings/sub/DeepShotsTest.class" in setA)
        assertTrue("persona/feature/settings/ConnectShotsTest.class" in setB)
        assertTrue("persona/feature/settings/NotificationGroupShotsTest.class" in setB)
        assertTrue("persona/feature/settings/SettingsCoreShotsTest.class" in setB)
        assertTrue("persona/feature/settings/sub/lowerShotsTest.class" in setB)
        assertTrue("persona/feature/settings/_LeadingUnderscoreShotsTest.class" in setB)
        assertTrue("persona/feature/settings/SettingsStateTest.class" in setCore)
    }

    @JUnitTest(expected = IllegalArgumentException::class)
    fun rejectsNonAlphanumericShotsPrefix() {
        val project = projectWithProperties()
        project.registerDebugUnitTestShotsShards(shotsShardAPrefixes = listOf('*'))
    }

    @JUnitTest fun kotlinBackendThreadsDefaultsToFourAndRespectsOverride() {
        val defaultProject = projectWithProperties()
        defaultProject.plugins.apply("org.jetbrains.kotlin.jvm")
        defaultProject.configureKotlinBackendThreads()
        val defaultArgs = defaultProject.extensions
            .getByType(HasConfigurableKotlinCompilerOptions::class.java)
            .compilerOptions.freeCompilerArgs.get()
        assertTrue(defaultArgs.contains("-Xbackend-threads=4"))

        val singleProject = projectWithProperties(mapOf("persona.kotlinBackendThreads" to "1"))
        singleProject.plugins.apply("org.jetbrains.kotlin.jvm")
        singleProject.configureKotlinBackendThreads()
        val singleArgs = singleProject.extensions
            .getByType(HasConfigurableKotlinCompilerOptions::class.java)
            .compilerOptions.freeCompilerArgs.get()
        assertFalse(singleArgs.any { it.startsWith("-Xbackend-threads=") })

        val customProject = projectWithProperties(mapOf("persona.kotlinBackendThreads" to "6"))
        customProject.plugins.apply("org.jetbrains.kotlin.jvm")
        customProject.configureKotlinBackendThreads()
        val customArgs = customProject.extensions
            .getByType(HasConfigurableKotlinCompilerOptions::class.java)
            .compilerOptions.freeCompilerArgs.get()
        assertTrue(customArgs.contains("-Xbackend-threads=6"))
    }

    @JUnitTest(expected = IllegalArgumentException::class)
    fun rejectsNegativeKotlinBackendThreads() {
        val project = projectWithProperties(mapOf("persona.kotlinBackendThreads" to "-1"))
        project.plugins.apply("org.jetbrains.kotlin.jvm")
        project.configureKotlinBackendThreads()
    }
}
