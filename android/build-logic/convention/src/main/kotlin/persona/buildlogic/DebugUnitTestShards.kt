package persona.buildlogic

import com.android.build.gradle.tasks.factory.AndroidUnitTest
import org.gradle.api.Project
import org.gradle.api.tasks.PathSensitivity
import org.gradle.api.tasks.testing.Test

/**
 * Registers complementary, build-cacheable unit-test shard tasks (`<baseTaskName>Shots` and `<baseTaskName>Core`)
 * partitioned by Shots test class glob include vs. exclude (#51464, #52100, #52195, #52374).
 *
 * When [shotsShardAPrefixes] is non-empty (e.g. `'D'..'M'`), also registers two strictly complementary Shots
 * sub-shards (`<baseTaskName>ShotsA` and `<baseTaskName>ShotsB`):
 * - `S`: all Shots test classes (`*Shots*.class` in any package)
 * - `P`: Shots test classes whose simple name starts with one of [shotsShardAPrefixes] (a strict subset of `S`)
 * - `<baseTaskName>ShotsA`: `include(P)` -> runs `P`
 * - `<baseTaskName>ShotsB`: `include(S)` + `exclude(P)` -> runs `S \ P`
 * - `<baseTaskName>Core`:   `exclude(S)` -> runs `U \ S`
 *
 * By pure set algebra (`P ⊆ S`), `ShotsA`, `ShotsB`, and `Core` are pairwise disjoint and their union is 100% of
 * `U` (every unit-test class, regardless of package, naming, or nested class), with zero custom Spec closures so
 * Gradle Build Cache and Configuration Cache keys stay clean and deterministic.
 *
 * The module's `:test` and base variant lifecycle tasks stay untouched for local whole-suite and `--tests` runs.
 */
fun Project.registerUnitTestShotsShards(
    baseTaskName: String = "testDebugUnitTest",
    variantLabel: String = "debug",
    maxHeapSize: String = "1536m",
    forkEvery: Long = 40L,
    shotsShardAPrefixes: List<Char> = emptyList(),
) {
    val shotsPattern = "**/*Shots*.class"
    val shardAPatterns = shotsShardAPrefixes.map { prefix ->
        require(prefix in 'A'..'Z' || prefix in 'a'..'z' || prefix in '0'..'9') {
            "shotsShardAPrefixes must contain ASCII alphanumeric characters (got '$prefix')"
        }
        "**/${prefix}*Shots*.class"
    }

    fun registerShard(
        taskName: String,
        descriptionText: String,
        includes: List<String> = emptyList(),
        excludes: List<String> = emptyList(),
    ) = tasks.register(taskName, Test::class.java) {
        group = "verification"
        description = descriptionText
        this.maxHeapSize = maxHeapSize
        this.forkEvery = forkEvery
        systemProperty("java.awt.headless", "true")
        jvmArgs(
            "--add-opens=java.base/java.io=ALL-UNNAMED",
            "--add-exports=java.base/jdk.internal.access=ALL-UNNAMED",
            "-XX:+ExitOnOutOfMemoryError",
        )
        if (includes.isNotEmpty()) {
            include(includes)
        }
        if (excludes.isNotEmpty()) {
            exclude(excludes)
        }
        reports.junitXml.outputLocation.set(layout.buildDirectory.dir("test-results/$taskName"))
        reports.html.outputLocation.set(layout.buildDirectory.dir("reports/tests/$taskName"))
    }

    val registered = mutableListOf(
        registerShard(
            taskName = "${baseTaskName}Shots",
            descriptionText = "Runs $path $variantLabel unit tests matching $shotsPattern.",
            includes = listOf(shotsPattern),
        ),
        registerShard(
            taskName = "${baseTaskName}Core",
            descriptionText = "Runs $path $variantLabel unit tests excluding $shotsPattern.",
            excludes = listOf(shotsPattern),
        ),
    )
    if (shardAPatterns.isNotEmpty()) {
        val prefixLabel = shotsShardAPrefixes.joinToString("")
        registered += registerShard(
            taskName = "${baseTaskName}ShotsA",
            descriptionText = "Runs $path $variantLabel Shots unit tests whose class name starts with [$prefixLabel].",
            includes = shardAPatterns,
        )
        registered += registerShard(
            taskName = "${baseTaskName}ShotsB",
            descriptionText = "Runs $path $variantLabel Shots unit tests excluding class names starting with [$prefixLabel].",
            includes = listOf(shotsPattern),
            excludes = shardAPatterns,
        )
    }

    // Wire upstream inputs directly from the base AndroidUnitTest task's FileCollections/Providers inside `afterEvaluate`
    // rather than `baseProvider.map { ... }`, because `TaskProvider.map` implicitly adds `dependsOn(base)` and would
    // run the entire unsharded suite before every shard.
    afterEvaluate {
        val base = tasks.named(baseTaskName, AndroidUnitTest::class.java).get()
        for (shardProvider in registered) {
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

/**
 * Registers complementary, build-cacheable debug unit-test shard tasks (`testDebugUnitTestShots`,
 * `testDebugUnitTestCore`, and optionally `testDebugUnitTestShotsA` / `testDebugUnitTestShotsB` when
 * [shotsShardAPrefixes] is non-empty).
 */
fun Project.registerDebugUnitTestShotsShards(
    maxHeapSize: String = "1536m",
    forkEvery: Long = 40L,
    shotsShardAPrefixes: List<Char> = emptyList(),
) = registerUnitTestShotsShards(
    baseTaskName = "testDebugUnitTest",
    variantLabel = "debug",
    maxHeapSize = maxHeapSize,
    forkEvery = forkEvery,
    shotsShardAPrefixes = shotsShardAPrefixes,
)

/**
 * Registers complementary, build-cacheable release unit-test shard tasks (`testReleaseUnitTestShots` and
 * `testReleaseUnitTestCore`). Call only when the release variant has unit tests enabled
 * (`-Ppersona.releaseUnitTests=true`).
 */
fun Project.registerReleaseUnitTestShotsShards(
    maxHeapSize: String = "1536m",
    forkEvery: Long = 40L,
) = registerUnitTestShotsShards(
    baseTaskName = "testReleaseUnitTest",
    variantLabel = "release",
    maxHeapSize = maxHeapSize,
    forkEvery = forkEvery,
)
