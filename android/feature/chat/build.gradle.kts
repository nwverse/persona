import com.android.build.gradle.tasks.factory.AndroidUnitTest
import org.gradle.api.tasks.PathSensitivity
import org.gradle.api.tasks.testing.Test
import persona.buildlogic.registerDebugUnitTestShotsShards

plugins {
    id("persona.android.library")
    // Its tests expect CoreText in Simplified Chinese (CoreTextFallback).
    id("persona.coretext.zh")
    id("persona.compose")
    id("persona.hilt")
}

android {
    namespace = "persona.feature.chat"
    buildFeatures { buildConfig = true }
    defaultConfig {
        buildConfigField("boolean", "FOCUS_LAB", (providers.gradleProperty("personaFocusLab").orNull == "true").toString())
    }
    // A message's source line is drawn on the JVM (Robolectric's native graphics) for its screenshots.
    testOptions {
        unitTests {
            isIncludeAndroidResources = true
            all {
                // Robolectric resource/theme tables and Compose state grow across 300+ test classes; recycle the worker
                // every 40 classes under a bounded 1.5 GiB heap (fits 2 parallel CI workers) and fail fast on OOM.
                it.maxHeapSize = "1536m"
                it.forkEvery = 40
                it.jvmArgs("-XX:+ExitOnOutOfMemoryError")
            }
        }
    }
    defaultConfig { testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner" }
}

dependencies {
    implementation(project(":core:contracts"))
    implementation(project(":core:domain"))
    // As in Inbox, only Debug needs the observer at runtime. Release inlines the false constant.
    debugImplementation(project(":core:data"))
    releaseCompileOnly(project(":core:data"))
    implementation(project(":core:designsystem"))
    implementation(project(":core:chatlist"))
    implementation(project(":core:navigation"))
    implementation(project(":core:moduleapi"))
    implementation(project(":feature:inbox"))
    implementation(project(":feature:files"))
    implementation(libs.androidx.activity)
    implementation(libs.androidx.webkit)
    implementation(libs.compose.ui)
    implementation(libs.compose.material3)
    implementation(libs.androidx.lifecycle.compose)
    implementation(libs.androidx.core)
    implementation(libs.androidx.navigation3.runtime)
    implementation(libs.coroutines.android)
    implementation(libs.serialization.json)
    implementation(libs.markdown)
    implementation(libs.coil.compose)
    testImplementation(libs.junit)
    testImplementation(libs.coroutines.test)
    testImplementation(project(":core:hub"))
    testImplementation(project(":core:data"))
    testImplementation("com.squareup.okhttp3:mockwebserver:${libs.versions.okhttp.get()}")
    testImplementation(platform(libs.compose.bom))
    testImplementation("androidx.compose.ui:ui-test-junit4")
    testImplementation("androidx.compose.ui:ui-test-manifest")
    testImplementation("org.robolectric:robolectric:4.17")
    testImplementation("androidx.test.ext:junit:1.3.0")
    androidTestImplementation(platform(libs.compose.bom))
    androidTestImplementation("androidx.compose.ui:ui-test-junit4")
    androidTestImplementation("androidx.test:runner:1.7.0")
    androidTestImplementation("androidx.test.ext:junit:1.3.0")
}

// Complementary, build-cacheable debug unit-test shards for CI (#51464, #52100, #53034, #53480):
//   - testDebugUnitTestShotsA: include("**/[C..O]*Shots*.class") (~66 classes / ~422 tests, ~49.6%-51.2% CI time)
//   - testDebugUnitTestShotsB: include("**/*Shots*.class") minus ShotsA (~68 classes / ~383 tests, ~48.8%-50.4% CI time)
//   - testDebugUnitTestShots:  include("**/*Shots*.class") (~134 classes / ~805 tests; kept for ad-hoc local runs)
//   - testDebugUnitTestCore:   exclude("**/*Shots*.class") (~377 classes / ~2,456 tests; kept for ad-hoc local runs)
//   - testDebugUnitTestCoreA / testDebugUnitTestCoreB: strictly complementary split of Core by simple class-name
//     prefix set P = ('C'..'L') (chosen from local + CI JUnit timings so CoreA ~50.5% / CoreB ~49.5%, 183 vs 194
//     classes, separating heavy [C]/[D]/[F] tests from [A]/[B]/[M]/[P]/[S]/[T]). Registered here rather than in
//     build-logic so the remote Android Gradle Build Cache stays valid.
registerDebugUnitTestShotsShards(shotsShardAPrefixes = ('C'..'O').toList())

val chatCoreShardAPrefixes = ('C'..'L').toList()

fun registerChatCoreSubShards() {
    val baseTaskName = "testDebugUnitTest"
    val shotsPattern = "**/*Shots*.class"
    val shardAPatterns = chatCoreShardAPrefixes.map { prefix -> "**/${prefix}*.class" }
    val prefixLabel = chatCoreShardAPrefixes.joinToString("")

    fun registerSubShard(
        taskName: String,
        descriptionText: String,
        includes: List<String> = emptyList(),
        excludes: List<String> = emptyList(),
    ) = tasks.register(taskName, Test::class.java) {
        group = "verification"
        description = descriptionText
        maxHeapSize = "1536m"
        forkEvery = 40L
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

    val coreA = registerSubShard(
        taskName = "${baseTaskName}CoreA",
        descriptionText = "Runs $path debug non-Shots unit tests whose class name starts with [$prefixLabel].",
        includes = shardAPatterns,
        excludes = listOf(shotsPattern),
    )
    val coreB = registerSubShard(
        taskName = "${baseTaskName}CoreB",
        descriptionText = "Runs $path debug non-Shots unit tests excluding class names starting with [$prefixLabel].",
        excludes = listOf(shotsPattern) + shardAPatterns,
    )

    // Wire upstream inputs directly inside afterEvaluate rather than baseProvider.map { ... } so Gradle does not
    // add an implicit dependsOn(base) that would run the entire unsharded suite before every shard.
    afterEvaluate {
        val base = tasks.named(baseTaskName, AndroidUnitTest::class.java).get()
        for (shardProvider in listOf(coreA, coreB)) {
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

registerChatCoreSubShards()

