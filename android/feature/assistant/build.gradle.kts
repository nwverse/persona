import persona.buildlogic.registerDebugUnitTestShotsShards

plugins {
    id("persona.android.library")
    // Its tests expect CoreText in Simplified Chinese (CoreTextFallback).
    id("persona.coretext.zh")
    id("persona.compose")
    id("persona.hilt")
}

android {
    namespace = "persona.feature.assistant"
    // The history drawer is drawn on the JVM (Robolectric's native graphics) for its pictures (AssistantDrawerShotsTest).
    testOptions {
        unitTests {
            isIncludeAndroidResources = true
            all {
                // Match Chat to bound retained Robolectric resources across drawer and settings tests.
                it.maxHeapSize = "1536m"
                it.forkEvery = 40
                it.jvmArgs("-XX:+ExitOnOutOfMemoryError")
            }
        }
    }
}

dependencies {
    implementation(project(":core:contracts"))
    implementation(project(":core:data"))
    implementation(project(":core:domain"))
    implementation(project(":core:designsystem"))
    implementation(project(":core:navigation"))
    implementation(project(":core:moduleapi"))
    implementation(project(":core:hub"))
    implementation(project(":feature:chat"))
    implementation(libs.okhttp)
    implementation(libs.compose.preview)
    implementation(libs.androidx.activity)
    implementation(libs.androidx.core)
    implementation(libs.androidx.lifecycle.compose)
    implementation(libs.coroutines.android)
    testImplementation(libs.junit)
    testImplementation(libs.coroutines.test)
    testImplementation("com.squareup.okhttp3:mockwebserver:${libs.versions.okhttp.get()}")
    testImplementation(platform(libs.compose.bom))
    testImplementation("androidx.compose.ui:ui-test-junit4")
    testImplementation("androidx.compose.ui:ui-test-manifest")
    testImplementation("org.robolectric:robolectric:4.17")
    testImplementation("androidx.test.ext:junit:1.3.0")
}

// Complementary, build-cacheable debug unit-test shards for CI (#52100, #52694):
//   - testDebugUnitTestShotsA: include("**/A*Shots*.class") (~12 classes / ~62 tests, ~142s CPU)
//   - testDebugUnitTestShotsB: include("**/*Shots*.class") minus ShotsA (~18 classes / ~57 tests, ~128s CPU)
//   - testDebugUnitTestCore:   exclude("**/*Shots*.class") (~132 classes / ~905 tests)
registerDebugUnitTestShotsShards(shotsShardAPrefixes = listOf('A'))
