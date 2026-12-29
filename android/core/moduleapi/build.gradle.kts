import java.io.File
import org.gradle.api.tasks.PathSensitivity
import org.gradle.api.tasks.testing.Test

// The module contract (#13430, docs/android/android.md "Modules"): what a `:module:*` project gives the app, and the only
// part of the app a module may name besides the other core modules. It names no module.
plugins {
    id("persona.android.library")
    id("persona.compose")
}

android { namespace = "persona.core.moduleapi" }

// UxInvariantsU6GovernanceTest reads the shared UI governance budget manifest from the repository root. Declaring the
// file as a test input with relative path sensitivity makes a change to region-budgets.json invalidate this module's
// unit test tasks (up-to-date check and build cache) without adding the manifest to other modules' test inputs.
val repositoryRoot = providers.gradleProperty("personaRepoRoot").map { File(it) }
    .getOrElse(rootProject.layout.projectDirectory.dir("..").asFile).toPath().normalize().toFile()
tasks.withType(Test::class.java).configureEach {
    inputs.file(File(repositoryRoot, "spec/ui-governance/region-budgets.json"))
        .withPropertyName("uiGovernanceRegionBudgets")
        .withPathSensitivity(PathSensitivity.RELATIVE)
}

dependencies {
    api(project(":core:navigation"))
    api(project(":core:designsystem"))
    api(project(":core:contracts"))
    api(libs.okhttp)
    api(libs.coroutines.core)
    implementation(libs.androidx.lifecycle.compose)
    testImplementation(libs.junit)
}
