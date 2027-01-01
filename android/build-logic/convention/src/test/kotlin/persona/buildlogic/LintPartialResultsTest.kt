package persona.buildlogic

import com.android.build.gradle.internal.lint.AndroidLintTask
import com.android.build.gradle.internal.lint.LintMode
import java.io.File
import java.nio.file.Files
import org.gradle.testfixtures.ProjectBuilder
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class LintPartialResultsTest {
    @Test fun canonicalizerIgnoresNonLintClasspathGracefully() {
        val temp = Files.createTempDirectory("lint-partial-results-test").toFile()
        try {
            val moduleDir = File(temp, "demo").apply { mkdirs() }
            val dataFile = File(moduleDir, "data").apply { writeBytes(byteArrayOf(1, 2, 3, 4)) }
            val fakeJar = File(temp, "empty.jar").apply { writeBytes(byteArrayOf()) }
            // When lint-checks internals are absent (for example an incompatible future Lint jar), fail open without corrupting files.
            ThreadConstraintCanonicalizer.canonicalizeAll(listOf(moduleDir), listOf(fakeJar))
            assertTrue(dataFile.isFile)
            assertEquals(listOf<Byte>(1, 2, 3, 4), dataFile.readBytes().toList())
        } finally {
            temp.deleteRecursively()
        }
    }

    @Test fun decouplerClearsDisallowedPropertyAndFileCollectionAndReLocksThem() {
        val project = ProjectBuilder.builder().build()
        val prop = project.objects.property(String::class.java)
        prop.set("upstream-partial-results")
        prop.disallowChanges()

        val files = project.objects.fileCollection()
        files.from(project.file("upstream/partial-results"))
        files.disallowChanges()

        UpstreamLintPartialResultsDecoupler.clearLockedProperty(prop)
        UpstreamLintPartialResultsDecoupler.clearLockedFileCollection(files)

        assertFalse(prop.isPresent)
        assertTrue(files.files.isEmpty())

        var propStillLocked = false
        try {
            prop.set("mutated-after-decouple")
        } catch (_: IllegalStateException) {
            propStillLocked = true
        }
        assertTrue("Property should remain locked with disallowChanges()", propStillLocked)

        var filesStillLocked = false
        try {
            files.from(project.file("other"))
        } catch (_: IllegalStateException) {
            filesStillLocked = true
        }
        assertTrue("ConfigurableFileCollection should remain locked with disallowChanges()", filesStillLocked)
    }

    @Test fun reportDecouplerClearsDependencyPartialResultsOnlyWhenReportingWithoutCheckDependenciesOrDynamicFeatures() {
        val project = ProjectBuilder.builder().build()
        val depDir = project.file("upstream/partial-results").apply { mkdirs() }
        val ownDir = project.file("own/partial-results").apply { mkdirs() }
        val nestedDir = project.file("own/unit-test-partial-results").apply { mkdirs() }
        val depModelDir = project.file("upstream/lint-model").apply { mkdirs() }
        val dynFeatureDir = project.file("dynamic/lint-model").apply { mkdirs() }

        fun registerTask(
            name: String,
            mode: LintMode,
            checkDeps: Boolean,
            withDynamicFeature: Boolean = false,
            runInProcess: Boolean = false,
        ): AndroidLintTask = project.tasks.register(name, AndroidLintTask::class.java) {
            lintMode.set(mode)
            lintTool.runInProcess.set(runInProcess)
            lintTool.runInProcess.disallowChanges()
            projectInputs.lintOptions.checkDependencies.set(checkDeps)
            partialResults.from(ownDir)
            nestedComponentPartialResults.from(nestedDir)
            mainDependencyLintModels.from(depModelDir)
            dependencyPartialResults.from(depDir)
            if (withDynamicFeature) {
                dynamicFeatureLintModels.from(dynFeatureDir)
            }
            dependencyPartialResults.disallowChanges()
        }.get()

        val reportingDefault = registerTask("lintReportDefault", LintMode.REPORTING, checkDeps = false)
        UpstreamLintPartialResultsDecoupler.decoupleReport(reportingDefault)
        assertTrue(reportingDefault.lintTool.runInProcess.get())
        assertTrue(reportingDefault.dependencyPartialResults.files.isEmpty())
        assertEquals(setOf(ownDir), reportingDefault.partialResults.files)
        assertEquals(setOf(nestedDir), reportingDefault.nestedComponentPartialResults.files)
        assertEquals(setOf(depModelDir), reportingDefault.mainDependencyLintModels.files)

        val reportingWithCheckDeps = registerTask("lintReportCheckDeps", LintMode.REPORTING, checkDeps = true)
        UpstreamLintPartialResultsDecoupler.decoupleReport(reportingWithCheckDeps)
        assertTrue(reportingWithCheckDeps.lintTool.runInProcess.get())
        assertEquals(setOf(depDir), reportingWithCheckDeps.dependencyPartialResults.files)

        val reportingWithDynamicFeature = registerTask(
            "lintReportDynamicFeature",
            LintMode.REPORTING,
            checkDeps = false,
            withDynamicFeature = true,
        )
        UpstreamLintPartialResultsDecoupler.decoupleReport(reportingWithDynamicFeature)
        assertTrue(reportingWithDynamicFeature.lintTool.runInProcess.get())
        assertEquals(setOf(depDir), reportingWithDynamicFeature.dependencyPartialResults.files)

        val baselineUpdate = registerTask("lintUpdateBaseline", LintMode.UPDATE_BASELINE, checkDeps = false)
        UpstreamLintPartialResultsDecoupler.decoupleReport(baselineUpdate)
        assertFalse(baselineUpdate.lintTool.runInProcess.get())
        assertEquals(setOf(depDir), baselineUpdate.dependencyPartialResults.files)
    }
}
