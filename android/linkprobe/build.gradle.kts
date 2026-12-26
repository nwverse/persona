plugins {
    id("persona.android.application")
}

android {
    testOptions { unitTests.isIncludeAndroidResources = true }
    namespace = "persona.linkprobe"
    defaultConfig {
        applicationId = providers.gradleProperty("personaLinkProbeApplicationId").getOrElse("com.example.persona.linkprobe")
        versionCode = 1
        versionName = "0.1"
    }
}

dependencies {
    implementation(libs.androidx.core)
    implementation(libs.coroutines.android)
    implementation(libs.serialization.json)
    implementation(libs.okhttp)
    testImplementation(libs.junit)
    testImplementation("org.robolectric:robolectric:4.17")
}

tasks.withType<Test>().configureEach {
    // LinkInteropTest runs only against a disposable hub that writes its pairing link to this file.
    providers.gradleProperty("linkProbePairFile").orNull?.let { systemProperty("linkprobe.pairFile", it) }
    providers.gradleProperty("linkProbeShots").orNull?.let { systemProperty("linkprobe.shots", it) }
}
