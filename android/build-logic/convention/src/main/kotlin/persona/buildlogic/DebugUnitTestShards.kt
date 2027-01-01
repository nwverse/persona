package persona.buildlogic

import com.android.build.gradle.tasks.factory.AndroidUnitTest
import org.gradle.api.Project
import org.gradle.api.tasks.PathSensitivity
import org.gradle.api.tasks.testing.Test

/**
 * Registers complementary, build-cacheable debug unit-test shard tasks (`testDebugUnitTestShots` and
 * `testDebugUnitTestCore`) partitioned by Shots test class glob include vs. exclude (#51464, #52100).
 *
 * Because both tasks use the exact same pattern as include vs. exclude against the same compiled test classes,
 * every debug unit-test class belongs to exactly one shard with zero omissions or overlap, while the module's
 * `:test` and `:testDebugUnitTest` lifecycle tasks stay untouched for local whole-suite and `--tests` runs.
 */
fun Project.registerDebugUnitTestShotsShards(
    maxHeapSize: String = "1536m",
    forkEvery: Long = 40L,
) {
    val shotsPattern = "**/*Shots*.class"

    fun registerShard(taskName: String, includeShots: Boolean) =
        tasks.register(taskName, Test::class.java) {
            group = "verification"
            description = if (includeShots) {
                "Runs $path debug unit tests matching $shotsPattern."
            } else {
                "Runs $path debug unit tests excluding $shotsPattern."
            }
            this.maxHeapSize = maxHeapSize
            this.forkEvery = forkEvery
            systemProperty("java.awt.headless", "true")
            jvmArgs(
                "--add-opens=java.base/java.io=ALL-UNNAMED",
                "--add-exports=java.base/jdk.internal.access=ALL-UNNAMED",
                "-XX:+ExitOnOutOfMemoryError",
            )
            if (includeShots) {
                include(shotsPattern)
            } else {
                exclude(shotsPattern)
            }
            reports.junitXml.outputLocation.set(layout.buildDirectory.dir("test-results/$taskName"))
            reports.html.outputLocation.set(layout.buildDirectory.dir("reports/tests/$taskName"))
        }

    val shotsShard = registerShard("testDebugUnitTestShots", includeShots = true)
    val coreShard = registerShard("testDebugUnitTestCore", includeShots = false)

    // Wire upstream inputs directly from `testDebugUnitTest`'s FileCollections/Providers inside `afterEvaluate` rather than
    // `baseProvider.map { ... }`, because `TaskProvider.map` implicitly adds `dependsOn(testDebugUnitTest)` and would run
    // the entire unsharded suite before every shard.
    afterEvaluate {
        val base = tasks.named("testDebugUnitTest", AndroidUnitTest::class.java).get()
        for (shardProvider in listOf(shotsShard, coreShard)) {
            shardProvider.configure {
                testClassesDirs = base.testClassesDirs
                classpath = base.classpath
                inputs.files(base.testConfigInputs.resourceApk)
                    .withPropertyName("androidResourceApk")
                    .withPathSensitivity(PathSensitivity.RELATIVE)
                inputs.files(base.testConfigInputs.mergedAssets)
                    .withPropertyName("androidMergedAssets")
                    .withPathSensitivity(PathSensitivity.RELATIVE)
                inputs.files(base.testConfigInputs.mergedManifest)
                    .withPropertyName("androidMergedManifest")
                    .withPathSensitivity(PathSensitivity.RELATIVE)
            }
        }
    }
}
