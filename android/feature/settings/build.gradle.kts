import com.android.build.gradle.tasks.factory.AndroidUnitTest
import org.gradle.api.tasks.PathSensitivity
import org.gradle.api.tasks.testing.Test
import persona.buildlogic.FileContentProperty
import persona.buildlogic.registerDebugUnitTestShotsShards

plugins {
    id("persona.android.library")
    // Its tests expect CoreText in Simplified Chinese (CoreTextFallback).
    id("persona.coretext.zh")
    id("persona.compose")
    id("persona.hilt")
}

android {
    namespace = "persona.feature.settings"
    // Plugins' views are rendered on the JVM (Robolectric's native graphics) for their pixel checks and screenshots.
    // Recycle the test worker every 40 classes under a bounded 1.5 GiB heap so Robolectric resource/theme tables do not
    // accumulate into Full GC stalls, and fail fast on OOM.
    testOptions {
        unitTests {
            isIncludeAndroidResources = true
            all {
                it.maxHeapSize = "1536m"
                it.forkEvery = 40
                // Robolectric's API 36 shared-memory setup accesses the JDK file-descriptor bridge.
                it.jvmArgs(
                    "--add-opens=java.base/java.io=ALL-UNNAMED",
                    "--add-exports=java.base/jdk.internal.access=ALL-UNNAMED",
                    "-XX:+ExitOnOutOfMemoryError",
                )
            }
        }
    }
    defaultConfig {
        manifestPlaceholders["googleOAuthScheme"] = "persona.oauth.unset"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }
    // Share WebBundleFixtures with unit and instrumentation tests via a dedicated sharedTest root so AGP's
    // SourceProviderInput does not expose all of src/test/kotlin to :feature:settings:lintAnalyzeDebugAndroidTest (#52100).
    sourceSets.named("test") {
        kotlin.srcDir("src/sharedTest/kotlin")
    }
    sourceSets.named("androidTest") {
        kotlin.srcDir("src/sharedTest/kotlin")
    }
}

dependencies {
    implementation(libs.androidx.activity)
    implementation(libs.androidx.lifecycle.compose)
    implementation("androidx.lifecycle:lifecycle-viewmodel-compose:2.11.0")
    implementation(libs.androidx.core)
    implementation(libs.zxing)
    implementation(libs.okhttp)
    // An extension's view (UI version 3): markdown, and a row's avatar or thumbnail loaded from https.
    implementation(libs.markdown)
    implementation(libs.coil.compose)
    implementation(libs.coil.network.okhttp)
    // An assistant card's html page: its own WebView and the bridge's message listener (AssistantHtml.kt).
    implementation(libs.androidx.webkit)
    implementation(libs.jsoup)
    implementation(libs.compose.preview)
    testImplementation(libs.junit)
    // An inbox item's page in pictures: the inbox's header over a plugin's body (InboxItemShotsTest).
    testImplementation(project(":feature:inbox"))
    testImplementation(libs.coroutines.test)
    testImplementation(platform(libs.compose.bom))
    testImplementation("androidx.compose.ui:ui-test-junit4")
    testImplementation("androidx.compose.ui:ui-test-manifest")
    debugImplementation("androidx.compose.ui:ui-test-manifest")
    testImplementation("org.robolectric:robolectric:4.17")
    testImplementation("androidx.test.ext:junit:1.3.0")
    androidTestImplementation(platform(libs.compose.bom))
    androidTestImplementation("androidx.compose.ui:ui-test-junit4")
    androidTestImplementation("androidx.test:runner:1.7.0")
    androidTestImplementation("androidx.test.ext:junit:1.3.0")
    implementation(project(":core:contracts"))
    implementation(project(":core:data"))
    implementation(project(":core:hub"))
    implementation(project(":core:domain"))
    implementation(project(":core:designsystem"))
    implementation(project(":core:navigation"))
    implementation(project(":core:moduleapi"))
    // #13402: the Settings › Notifications Extension alerts load syncs the per-category notification channels (T16).
    implementation(project(":platform:notify"))
}

// Compare the real feature reader in its own module, without a dependency from Core to an Android feature.
providers.gradleProperty("personaGraphTrace").orNull?.let { trace ->
    tasks.withType<Test>().configureEach {
        jvmArgumentProviders.add(FileContentProperty("persona.graph.trace", files(trace)))
    }
}

// Complementary, build-cacheable debug unit-test shards for CI (#52100, #52374, #53034):
//   - testDebugUnitTestShotsA: include("**/[D..L]*Shots*.class") (~54 classes / ~186 tests, 4 heavy >20s classes)
//   - testDebugUnitTestShotsB: include("**/*Shots*.class") minus ShotsA (~38 classes / ~156 tests, 4 heavy >20s classes)
//   - testDebugUnitTestCore:   exclude("**/*Shots*.class") (~247 classes / ~1,777 tests; kept for ad-hoc local runs)
//   - testDebugUnitTestCoreA / testDebugUnitTestCoreB: strictly complementary split of Core by simple class-name
//     prefix set P = ('D'..'M') (chosen from local + CI JUnit timings so CoreA ~50.5%-51.5% / CoreB ~48.5%-49.5%,
//     131 vs 116 classes, separating heavy [E]/[M] tests from [A]/[N]/[P]/[R]/[S]). Registered here rather than in
//     build-logic so the remote Android Gradle Build Cache stays valid.
registerDebugUnitTestShotsShards(shotsShardAPrefixes = ('D'..'L').toList())

val settingsCoreShardAPrefixes = ('D'..'M').toList()

fun registerSettingsCoreSubShards() {
    val baseTaskName = "testDebugUnitTest"
    val shotsPattern = "**/*Shots*.class"
    val shardAPatterns = settingsCoreShardAPrefixes.map { prefix -> "**/${prefix}*.class" }
    val prefixLabel = settingsCoreShardAPrefixes.joinToString("")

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

registerSettingsCoreSubShards()
