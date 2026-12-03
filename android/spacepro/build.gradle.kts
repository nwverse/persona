import javax.inject.Inject

plugins {
    id("persona.android.application")
    id("persona.spatial.compose")
    id("org.jetbrains.kotlin.plugin.serialization")
    alias(libs.plugins.ksp)
}

val spaceProAppId = providers.gradleProperty("personaSpaceProApplicationId")
    .getOrElse("com.example.persona.spacepro")
val spaceProAppLabel = providers.gradleProperty("personaSpaceProAppLabel")
    .getOrElse("Persona")
val spaceProVersionCode = providers.gradleProperty("personaSpaceProVersionCode")
    .map(String::toInt)
    .getOrElse(1)
val spaceProVersionName = providers.gradleProperty("personaSpaceProVersionName")
    .getOrElse("V1.0.0")

// Package the production site from its own build. The headset serves its workers, WASM and lazy chunks unchanged.
val repository = rootProject.projectDir.parentFile
val hubWeb = repository.resolve("web")
val buildHubWeb by tasks.registering(Exec::class) {
    workingDir(hubWeb)
    commandLine("npm", "run", "build")
    inputs.files(fileTree(hubWeb) {
        exclude("node_modules/**", "dist/**", "public/pake/**", "**/*.tsbuildinfo", "test-results/**", "playwright-report/**")
    })
    inputs.files(repository.resolve("server/go.mod"), repository.resolve("server/go.sum"))
    inputs.dir(repository.resolve("server/cmd/password-wasm"))
    inputs.dir(repository.resolve("server/internal/passwordpake"))
    outputs.dir(hubWeb.resolve("dist"))
}
abstract class StageHubWeb : DefaultTask() {
    @get:InputDirectory
    @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val site: DirectoryProperty

    @get:OutputDirectory
    abstract val outputDirectory: DirectoryProperty

    @get:Inject
    abstract val fileSystem: FileSystemOperations

    @TaskAction
    fun stage() {
        fileSystem.sync {
            from(site) { into("hub-web") }
            into(outputDirectory)
        }
    }
}

val stageHubWeb = tasks.register<StageHubWeb>("stageHubWeb") {
    dependsOn(buildHubWeb)
    site.set(hubWeb.resolve("dist"))
    outputDirectory.set(layout.buildDirectory.dir("generated/personaWebAssets"))
}

androidComponents.onVariants { variant ->
    variant.sources.assets?.addGeneratedSourceDirectory(stageHubWeb, StageHubWeb::outputDirectory)
}

android {
    namespace = "persona.spacepro"
    // App Functions (androidx.appfunctions) needs the API 37 platform; minSdk and targetSdk stay 35
    // so PICO OS behaviour changes are not opted in.
    compileSdk = 37

    defaultConfig {
        applicationId = spaceProAppId
        minSdk = 35
        targetSdk = 35
        versionCode = spaceProVersionCode
        versionName = spaceProVersionName

        manifestPlaceholders["spaceproAppLabel"] = spaceProAppLabel
        ndk {
            abiFilters += "arm64-v8a"
        }
        androidResources {
            noCompress += listOf(".bundle", ".glb", ".ktx", ".usdz")
        }
        vectorDrawables {
            useSupportLibrary = true
        }
    }

    buildTypes {
        debug {
            isMinifyEnabled = false
        }
        release {
            isMinifyEnabled = true
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro",
            )
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    buildFeatures {
        compose = true
        buildConfig = true
    }

    packaging {
        jniLibs {
            // Uncompressed aligned .so storage preserves 16 KB (0x4000) ELF page alignment on Android 15/16.
            useLegacyPackaging = false
        }
        resources {
            excludes += setOf(
                "META-INF/LICENSE*",
                "META-INF/NOTICE*",
                "META-INF/AL2.0",
                "META-INF/LGPL2.1",
                "META-INF/versions/9/OSGI-INF/MANIFEST.MF",
            )
        }
    }
}

dependencies {
    implementation(project(":core:contracts"))
    implementation(project(":core:domain"))
    implementation(project(":core:hub"))
    implementation(project(":core:demo"))
    implementation(project(":core:terminal"))

    implementation(libs.androidx.core)
    implementation(libs.androidx.annotation)
    implementation(libs.androidx.appcompat)
    implementation(libs.androidx.webkit)
    implementation(libs.androidx.lifecycle.spatial)
    implementation(libs.coroutines.android)
    implementation(libs.serialization.json)
    implementation(libs.okhttp)
    implementation("io.ktor:ktor-server-cio-jvm:3.6.2")
    implementation("io.ktor:ktor-server-websockets-jvm:3.6.2")
    implementation(libs.zxing)
    implementation(libs.androidx.appfunctions)
    ksp(libs.androidx.appfunctions.compiler)

    implementation(platform(libs.pico.spatial.bom))
    implementation(libs.pico.spatial.core)
    implementation(libs.pico.spatial.foundation)
    implementation(libs.pico.spatial.ui.platform)
    implementation(libs.pico.spatial.ui.foundation)
    implementation(libs.pico.spatial.ui.design)

    testImplementation(libs.junit)
    testImplementation(libs.coroutines.test)
    testImplementation("com.squareup.okhttp3:mockwebserver:${libs.versions.okhttp.get()}")
    testImplementation("com.squareup.okhttp3:okhttp-tls:${libs.versions.okhttp.get()}")
}

// Required by PICO Spatial BOM 6.3.4 so upstream Jetpack Compose UI artifacts do not collide with Spatial UI.
configurations.all {
    resolutionStrategy {
        exclude("androidx.compose.ui", "ui")
        exclude("androidx.compose.ui", "ui-graphics")
        exclude("androidx.compose.ui", "ui-text")
        exclude("androidx.compose.foundation", "foundation")
    }
}
