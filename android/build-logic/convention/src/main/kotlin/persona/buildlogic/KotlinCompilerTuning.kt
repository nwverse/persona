package persona.buildlogic

import org.gradle.api.Project
import org.jetbrains.kotlin.gradle.dsl.HasConfigurableKotlinCompilerOptions

/**
 * Configures bounded parallel JVM IR backend codegen (`-Xbackend-threads`) for Kotlin compilations (#52374).
 *
 * Kotlin 2.4's JVM IR backend runs single-threaded by default (`-Xbackend-threads=1`), turning large modules such as
 * `:spacepro` (217k LOC, 3,379 classes), `:feature:settings` (3,232 classes), `:feature:chat`, and `:app` into a
 * serial compilation bottleneck on core-change cache misses.
 *
 * A fixed default of 4 backend threads is applied uniformly across local builds, `main` cache warm-up, and PR runs so
 * remote Gradle Build Cache keys stay 100% consistent and never split between local/CI/PR builds. Output `.class`
 * files are byte-identical to single-threaded codegen (verified across `:spacepro` and `:feature:settings`).
 * Pass `-Ppersona.kotlinBackendThreads=<N>` (0 for all cores, or a positive integer) only for explicit debugging or
 * benchmarking.
 */
internal const val DEFAULT_KOTLIN_BACKEND_THREADS = 4

fun Project.configureKotlinBackendThreads() {
    val raw = providers.gradleProperty("persona.kotlinBackendThreads").orNull?.trim()
    val threads = if (raw.isNullOrEmpty()) {
        DEFAULT_KOTLIN_BACKEND_THREADS
    } else {
        val parsed = raw.toIntOrNull()
        require(parsed != null && parsed >= 0) {
            "persona.kotlinBackendThreads must be a non-negative integer (got '$raw')"
        }
        parsed
    }
    if (threads == 1) return
    extensions.configure(HasConfigurableKotlinCompilerOptions::class.java) {
        compilerOptions.freeCompilerArgs.add("-Xbackend-threads=$threads")
    }
}
