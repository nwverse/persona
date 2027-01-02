package persona.buildlogic

import com.android.build.gradle.internal.lint.AndroidLintAnalysisTask
import com.android.build.gradle.internal.lint.AndroidLintWorkAction
import com.android.build.gradle.internal.lint.LintMode
import java.io.File
import java.io.StringWriter
import java.net.URLClassLoader
import java.nio.charset.StandardCharsets
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import java.util.concurrent.Callable
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import javax.tools.ToolProvider
import javax.xml.parsers.DocumentBuilderFactory
import javax.xml.transform.OutputKeys
import javax.xml.transform.TransformerFactory
import javax.xml.transform.dom.DOMSource
import javax.xml.transform.stream.StreamResult
import org.gradle.api.Action
import org.gradle.api.GradleException
import org.gradle.api.Project
import org.gradle.api.Task
import org.gradle.api.logging.Logging
import org.w3c.dom.Document
import org.w3c.dom.Element
import org.w3c.dom.Node

/**
 * Opt-in parallel UAST source sharding for large [AndroidLintAnalysisTask] invocations (#52266).
 *
 * AGP 9.5's `AndroidLintAnalysisTask` runs Kotlin K2 FIR / UAST analysis single-threaded across every source file in a
 * module (`:spacepro` 245 files / 217k LOC taking ~3m51s, `:feature:settings` 254 files / 82k LOC taking ~3m13s,
 * `:feature:chat` 302 files / 95k LOC taking ~2m31s on core-change cache misses).
 *
 * When `-Ppersona.lintShards=<N>` (N >= 2) is passed:
 * - Main `lintAnalyze*` tasks with at least [MIN_FILES_TO_SHARD] Kotlin/Java source files run `N` parallel shard JVMs.
 * - Unit-test `lintAnalyze*UnitTest` tasks with at least [MIN_FILES_TO_SHARD] test files run `persona.lintTestShards`
 *   (default `min(N, 2)`) parallel shard JVMs.
 * - Every shard keeps 100% of `javaSourceFolders` / `testSourceFolders` in `FirUastEnvironment` for exact K2 FIR
 *   symbol resolution and overrides `Project.getUastSourceList` to visit only its LPT-balanced file slice.
 * - Shard outputs (`lint-definite.xml`, `lint-provisional.xml`, `lint-partial.xml` including `ResourceUsageModel.merge`,
 *   `lint-resources.xml`, and `ThreadConstraint/`) are merged deterministically into `partialResultsDirectory/out` so
 *   `lintReportDebug` produces identical SARIF/XML/HTML/TXT findings with zero disabled rules.
 *
 * When `persona.lintShards` is unset or `<= 1` (the local default), no custom action is attached to
 * `AndroidLintAnalysisTask`, leaving AGP's default execution and Build Cache keys completely untouched.
 */
fun Project.configureParallelLintAnalysis() {
    val mainShards = providers.gradleProperty("persona.lintShards")
        .map { it.trim().toIntOrNull() ?: 1 }
        .getOrElse(1)
    if (mainShards < 2) return
    val testShards = providers.gradleProperty("persona.lintTestShards")
        .map { it.trim().toIntOrNull() ?: minOf(mainShards, 2) }
        .getOrElse(minOf(mainShards, 2))
    val shardHeap = providers.gradleProperty("persona.lintShardHeapSize")
        .orElse("3g")
        .get()
    val shardCpus = providers.gradleProperty("persona.lintShardCpus")
        .map { it.trim().toIntOrNull() ?: 2 }
        .getOrElse(2)

    afterEvaluate {
        tasks.withType(AndroidLintAnalysisTask::class.java).configureEach {
            val isUnitTest = name.endsWith("UnitTest")
            val isAndroidTest = name.endsWith("AndroidTest")
            val isTestFixtures = name.endsWith("TestFixtures")
            if (isAndroidTest || isTestFixtures || fatalOnly.orNull == true) return@configureEach
            val requestedShards = if (isUnitTest) testShards else mainShards
            if (requestedShards < 2) return@configureEach
            val componentKind = if (isUnitTest) "unitTest" else "main"
            val originalActions = actions.toList()
            actions.clear()
            doLast(
                ParallelLintAnalysisAction(
                    shardCount = requestedShards,
                    componentKind = componentKind,
                    shardHeapSize = shardHeap,
                    shardCpus = shardCpus,
                    fallbackActions = originalActions,
                ),
            )
        }
    }
}

internal object ParallelLintSharding {
    internal const val MIN_FILES_TO_SHARD = 80
    private val logger = Logging.getLogger(ParallelLintSharding::class.java)
    private val compiledHelpers = ConcurrentHashMap<String, File>()

    /**
     * Partition [files] into [shardCount] non-empty buckets balanced by file byte size (LPT scheduling),
     * breaking ties deterministically by canonical path.
     */
    fun partitionFiles(files: List<File>, shardCount: Int): List<List<File>> {
        if (shardCount <= 1 || files.size < shardCount) return listOf(files.sortedBy { it.path })
        val sorted = files
            .map { it.canonicalFile }
            .distinct()
            .sortedWith(compareByDescending<File> { it.length() }.thenBy { it.path })
        if (sorted.size < shardCount) return listOf(sorted)
        val buckets = Array(shardCount) { ArrayList<File>() }
        val loads = LongArray(shardCount)
        for (file in sorted) {
            var lightest = 0
            for (i in 1 until shardCount) {
                if (loads[i] < loads[lightest]) {
                    lightest = i
                }
            }
            buckets[lightest].add(file)
            loads[lightest] += maxOf(1L, file.length())
        }
        return buckets.map { it.sortedBy(File::getPath) }
    }

    /**
     * Collect all `.kt` and `.java` files inside the `<sourceProvider>` `javaDirectories` declared in [variantXml]
     * under `<sourceProviders>` (for `main`) or `<testSourceProviders>` (for `unitTest`).
     */
    fun discoverVariantSourceFiles(moduleDir: File, variantXml: File, componentKind: String): List<File> {
        val factory = DocumentBuilderFactory.newInstance()
        val doc = factory.newDocumentBuilder().parse(variantXml)
        val containerTag = if (componentKind == "unitTest") "testSourceProviders" else "sourceProviders"
        val containers = doc.getElementsByTagName(containerTag)
        val found = LinkedHashSet<File>()
        for (i in 0 until containers.length) {
            val container = containers.item(i) as? Element ?: continue
            val providers = container.getElementsByTagName("sourceProvider")
            for (j in 0 until providers.length) {
                val sp = providers.item(j) as? Element ?: continue
                if (componentKind == "unitTest" && sp.getAttribute("unitTest") != "true") continue
                val javaDirs = sp.getAttribute("javaDirectories")
                if (javaDirs.isNullOrBlank()) continue
                for (rawDir in javaDirs.split(File.pathSeparatorChar)) {
                    val trimmed = rawDir.trim()
                    if (trimmed.isEmpty()) continue
                    val dir = File(trimmed).let { if (it.isAbsolute) it else File(moduleDir, trimmed) }
                    if (!dir.isDirectory) continue
                    dir.walkTopDown()
                        .filter { it.isFile && (it.name.endsWith(".kt") || it.name.endsWith(".java")) }
                        .forEach { found.add(it.canonicalFile) }
                }
            }
        }
        return found.sortedBy(File::getPath)
    }

    /**
     * Compile the bundled `ParallelLintShardMain.java` once per Lint classpath fingerprint so shard JVMs run against
     * AGP's exact resolved `lintTool.classpath` without adding external Maven dependencies to `build-logic`.
     */
    fun ensureShardMainCompiled(lintClasspath: List<File>): File? {
        val sorted = lintClasspath.filter(File::isFile).sortedBy(File::getAbsolutePath)
        if (sorted.isEmpty()) return null
        val sourceText = ParallelLintSharding::class.java
            .getResourceAsStream("/persona/buildlogic/ParallelLintShardMain.java")
            ?.bufferedReader(StandardCharsets.UTF_8)
            ?.use { it.readText() }
            ?: return null
        val digest = MessageDigest.getInstance("SHA-256")
        digest.update(sourceText.toByteArray(StandardCharsets.UTF_8))
        for (jar in sorted) {
            digest.update(jar.absolutePath.toByteArray(StandardCharsets.UTF_8))
            digest.update(jar.length().toString().toByteArray(StandardCharsets.UTF_8))
        }
        val key = digest.digest().joinToString("") { "%02x".format(it) }.take(16)
        return compiledHelpers.computeIfAbsent(key) {
            val outDir = File(System.getProperty("java.io.tmpdir"), "persona-lint-shard-helper-$key")
            val marker = File(outDir, "com/android/tools/lint/ParallelLintShardMain.class")
            if (marker.isFile) return@computeIfAbsent outDir
            val staging = Files.createTempDirectory("persona-lint-shard-compile-").toFile()
            try {
                val srcFile = File(staging, "com/android/tools/lint/ParallelLintShardMain.java").apply {
                    parentFile.mkdirs()
                    writeText(sourceText, StandardCharsets.UTF_8)
                }
                val classesDir = File(staging, "classes").apply { mkdirs() }
                val compiler = ToolProvider.getSystemJavaCompiler()
                if (compiler != null) {
                    val cpArg = sorted.joinToString(File.pathSeparator) { it.absolutePath }
                    val rc = compiler.run(
                        null, null, null,
                        "-cp", cpArg,
                        "-d", classesDir.absolutePath,
                        srcFile.absolutePath,
                    )
                    if (rc != 0 || !File(classesDir, "com/android/tools/lint/ParallelLintShardMain.class").isFile) {
                        logger.info("ParallelLintShardMain javac returned {}; falling back to default Lint action", rc)
                        return@computeIfAbsent File("")
                    }
                } else {
                    return@computeIfAbsent File("")
                }
                outDir.mkdirs()
                classesDir.copyRecursively(outDir, overwrite = true)
                outDir
            } finally {
                staging.deleteRecursively()
            }
        }.takeIf { it.path.isNotEmpty() && File(it, "com/android/tools/lint/ParallelLintShardMain.class").isFile }
    }

    /**
     * Merge partial-result output directories produced by shards `0..N-1` into [targetOutDir] deterministically.
     */
    fun mergeShardOutputs(
        shardOutDirs: List<File>,
        targetOutDir: File,
        lintClasspath: List<File>,
    ) {
        if (targetOutDir.exists()) {
            targetOutDir.deleteRecursively()
        }
        targetOutDir.mkdirs()
        if (shardOutDirs.isEmpty()) return

        // 1. lint-resources.xml: produced by shard 0 (which owns all resourceFolders).
        val resXml = File(shardOutDirs[0], "lint-resources.xml")
        if (resXml.isFile) {
            Files.copy(resXml.toPath(), File(targetOutDir, "lint-resources.xml").toPath(), StandardCopyOption.REPLACE_EXISTING)
        }

        // 2. lint-definite.xml and lint-provisional.xml: deduplicated deterministic union of <incident> elements.
        mergeIncidentXmlFiles(
            shardOutDirs.map { File(it, "lint-definite.xml") }.filter(File::isFile),
            File(targetOutDir, "lint-definite.xml"),
        )
        mergeIncidentXmlFiles(
            shardOutDirs.map { File(it, "lint-provisional.xml") }.filter(File::isFile),
            File(targetOutDir, "lint-provisional.xml"),
        )

        // 3. lint-partial.xml: recursive LintMap merge with ResourceUsageModel.merge for UnusedResources.
        mergePartialXmlFiles(
            shardOutDirs.map { File(it, "lint-partial.xml") }.filter(File::isFile),
            File(targetOutDir, "lint-partial.xml"),
            lintClasspath,
        )

        // 4. ThreadConstraint/ (or any other extra files emitted by shard 0).
        val tc0 = File(shardOutDirs[0], "ThreadConstraint")
        if (tc0.isDirectory) {
            tc0.copyRecursively(File(targetOutDir, "ThreadConstraint"), overwrite = true)
        }
        for (extra in shardOutDirs[0].listFiles().orEmpty()) {
            if (extra.name in setOf("lint-definite.xml", "lint-provisional.xml", "lint-partial.xml", "lint-resources.xml", "ThreadConstraint")) {
                continue
            }
            val dst = File(targetOutDir, extra.name)
            if (extra.isDirectory) {
                extra.copyRecursively(dst, overwrite = true)
            } else {
                Files.copy(extra.toPath(), dst.toPath(), StandardCopyOption.REPLACE_EXISTING)
            }
        }
    }

    internal fun mergeIncidentXmlFiles(inputs: List<File>, output: File) {
        if (inputs.isEmpty()) return
        val factory = DocumentBuilderFactory.newInstance()
        val builder = factory.newDocumentBuilder()
        val baseDoc = builder.parse(inputs[0])
        val baseRoot = baseDoc.documentElement

        // Preserve exact per-shard multiplicity (e.g. if a detector legitimately emits two identical incidents in
        // one source file, such as MissingOnRenderProcessGone on an anonymous WebViewClient) while taking the max
        // count across shards so shared classfile/manifest/resource findings emitted by multiple shards are never
        // duplicated.
        val maxCountByKey = LinkedHashMap<String, Int>()
        val sampleByKey = LinkedHashMap<String, Element>()
        fun collectFrom(doc: Document) {
            val root = doc.documentElement
            val localCounts = LinkedHashMap<String, Int>()
            var child = root.firstChild
            while (child != null) {
                if (child is Element && child.tagName == "incident") {
                    val key = canonicalNodeString(child)
                    localCounts[key] = (localCounts[key] ?: 0) + 1
                    if (key !in sampleByKey) {
                        sampleByKey[key] = baseDoc.importNode(child, true) as Element
                    }
                }
                child = child.nextSibling
            }
            for ((key, count) in localCounts) {
                val prev = maxCountByKey[key] ?: 0
                if (count > prev) {
                    maxCountByKey[key] = count
                }
            }
        }

        collectFrom(baseDoc)
        for (i in 1 until inputs.size) {
            collectFrom(builder.parse(inputs[i]))
        }

        while (baseRoot.firstChild != null) {
            baseRoot.removeChild(baseRoot.firstChild)
        }
        for (key in maxCountByKey.keys.sorted()) {
            val count = maxCountByKey[key] ?: 0
            val sample = sampleByKey[key] ?: continue
            for (c in 0 until count) {
                baseRoot.appendChild(if (c == 0) sample else sample.cloneNode(true))
            }
        }
        writeDocument(baseDoc, output)
    }

    internal fun mergePartialXmlFiles(inputs: List<File>, output: File, lintClasspath: List<File>) {
        if (inputs.isEmpty()) return
        val factory = DocumentBuilderFactory.newInstance()
        val builder = factory.newDocumentBuilder()
        val baseDoc = builder.parse(inputs[0])
        val baseRoot = baseDoc.documentElement

        val mergedMaps = LinkedHashMap<String, Element>()
        fun absorb(doc: Document) {
            val root = doc.documentElement
            var child = root.firstChild
            while (child != null) {
                if (child is Element && child.tagName == "map") {
                    val mapId = child.getAttribute("id")
                    val existing = mergedMaps[mapId]
                    if (existing == null) {
                        mergedMaps[mapId] = baseDoc.importNode(child, true) as Element
                    } else {
                        mergeMapElements(baseDoc, existing, child, mapId, lintClasspath)
                    }
                }
                child = child.nextSibling
            }
        }

        absorb(baseDoc)
        for (i in 1 until inputs.size) {
            absorb(builder.parse(inputs[i]))
        }

        while (baseRoot.firstChild != null) {
            baseRoot.removeChild(baseRoot.firstChild)
        }
        for (mapId in mergedMaps.keys.sorted()) {
            baseRoot.appendChild(mergedMaps[mapId]!!)
        }
        writeDocument(baseDoc, output)
    }

    private fun mergeMapElements(
        targetDoc: Document,
        target: Element,
        source: Element,
        topLevelMapId: String,
        lintClasspath: List<File>,
    ) {
        val targetChildren = childElements(target)
        val sourceChildren = childElements(source)
        // Detect integer-indexed list maps (e.g., UnsafeImplicitIntentLaunch actionsSent -> "0", "1", ... or
        // UnsafeIntentLaunch incidents -> "0", "1", ...) where every key is a non-negative integer.
        val isIndexedList = (targetChildren.isNotEmpty() || sourceChildren.isNotEmpty()) &&
            targetChildren.all { elementKey(it).toIntOrNull() != null } &&
            sourceChildren.all { elementKey(it).toIntOrNull() != null }

        if (isIndexedList) {
            val existingCanon = LinkedHashSet<String>()
            var nextIdx = 0
            for (el in targetChildren) {
                existingCanon.add(canonicalNodeStringWithoutId(el))
                val idx = elementKey(el).toIntOrNull()
                if (idx != null && idx >= nextIdx) nextIdx = idx + 1
            }
            for (el in sourceChildren) {
                val canon = canonicalNodeStringWithoutId(el)
                if (existingCanon.add(canon)) {
                    val imported = targetDoc.importNode(el, true) as Element
                    if (imported.hasAttribute("id")) {
                        imported.setAttribute("id", nextIdx.toString())
                    } else if (imported.hasAttribute("name")) {
                        imported.setAttribute("name", nextIdx.toString())
                    }
                    nextIdx++
                    target.appendChild(imported)
                }
            }
            return
        }

        val byKey = LinkedHashMap<String, Element>()
        for (el in targetChildren) {
            byKey[el.tagName + ":" + elementKey(el)] = el
        }
        for (srcEl in sourceChildren) {
            val key = srcEl.tagName + ":" + elementKey(srcEl)
            val existing = byKey[key]
            if (existing == null) {
                val imported = targetDoc.importNode(srcEl, true) as Element
                target.appendChild(imported)
                byKey[key] = imported
            } else if (existing.tagName == "map" && srcEl.tagName == "map") {
                mergeMapElements(targetDoc, existing, srcEl, topLevelMapId, lintClasspath)
            } else if (
                topLevelMapId == "UnusedResources" &&
                existing.tagName == "entry" &&
                existing.getAttribute("name") == "model" &&
                srcEl.tagName == "entry" &&
                srcEl.getAttribute("name") == "model"
            ) {
                val mergedModel = mergeResourceUsageModels(
                    existing.getAttribute("string"),
                    srcEl.getAttribute("string"),
                    lintClasspath,
                )
                if (mergedModel != null) {
                    existing.setAttribute("string", mergedModel)
                }
            }
        }
    }

    internal fun mergeResourceUsageModels(
        firstSerialized: String,
        secondSerialized: String,
        lintClasspath: List<File>,
    ): String? {
        if (firstSerialized.isBlank()) return secondSerialized
        if (secondSerialized.isBlank()) return firstSerialized
        if (firstSerialized == secondSerialized) return firstSerialized
        val jars = lintClasspath.filter(File::isFile)
        if (jars.isEmpty()) return null
        return try {
            val loader = URLClassLoader(jars.map { it.toURI().toURL() }.toTypedArray(), null)
            loader.use { cl ->
                val cls = cl.loadClass("com.android.ide.common.resources.usage.ResourceUsageModel")
                val deserialize = cls.getMethod("deserialize", String::class.java)
                val merge = cls.getMethod("merge", cls)
                val serialize = cls.getMethod("serialize", Boolean::class.javaPrimitiveType)
                val m1 = deserialize.invoke(null, firstSerialized)
                val m2 = deserialize.invoke(null, secondSerialized)
                merge.invoke(m1, m2)
                serialize.invoke(m1, true) as String
            }
        } catch (error: Exception) {
            logger.info("Skipping ResourceUsageModel.merge fallback: {}", error.message)
            null
        }
    }

    private fun childElements(parent: Element): List<Element> {
        val list = ArrayList<Element>()
        var node = parent.firstChild
        while (node != null) {
            if (node is Element) list.add(node)
            node = node.nextSibling
        }
        return list
    }

    private fun elementKey(el: Element): String = when {
        el.hasAttribute("id") -> el.getAttribute("id")
        el.hasAttribute("name") -> el.getAttribute("name")
        else -> ""
    }

    private fun canonicalNodeString(node: Node): String {
        val transformer = TransformerFactory.newInstance().newTransformer().apply {
            setOutputProperty(OutputKeys.OMIT_XML_DECLARATION, "yes")
            setOutputProperty(OutputKeys.INDENT, "no")
        }
        val writer = StringWriter()
        transformer.transform(DOMSource(node), StreamResult(writer))
        return writer.toString().replace(Regex("\\s+"), " ").trim()
    }

    private fun canonicalNodeStringWithoutId(el: Element): String {
        val clone = el.cloneNode(true) as Element
        if (clone.hasAttribute("id")) clone.removeAttribute("id")
        if (clone.hasAttribute("name")) clone.removeAttribute("name")
        return canonicalNodeString(clone)
    }

    private fun writeDocument(doc: Document, output: File) {
        output.parentFile.mkdirs()
        val transformer = TransformerFactory.newInstance().newTransformer().apply {
            setOutputProperty(OutputKeys.ENCODING, "UTF-8")
            setOutputProperty(OutputKeys.INDENT, "no")
        }
        output.outputStream().use { out ->
            transformer.transform(DOMSource(doc), StreamResult(out))
        }
    }
}

internal class ParallelLintAnalysisAction(
    private val shardCount: Int,
    private val componentKind: String,
    private val shardHeapSize: String,
    private val shardCpus: Int,
    private val fallbackActions: List<Action<in Task>>,
) : Action<Task> {
    private val logger = Logging.getLogger(ParallelLintAnalysisAction::class.java)

    override fun execute(task: Task) {
        val analysisTask = task as? AndroidLintAnalysisTask
        if (analysisTask == null || shardCount < 2) {
            runFallback(task)
            return
        }

        // 1. Write the exact AGP lint model XML first using AGP's own method.
        val writeModelMethod = AndroidLintAnalysisTask::class.java.getDeclaredMethod("writeLintModelFile").apply {
            isAccessible = true
        }
        writeModelMethod.invoke(analysisTask)

        val modelDir = analysisTask.lintModelDirectory.get().asFile
        val variantName = analysisTask.variantInputs.name.get()
        val variantXml = File(modelDir, "$variantName.xml")
        if (!variantXml.isFile) {
            runFallback(task)
            return
        }

        val moduleDir = File(analysisTask.projectInputs.projectDirectoryPath.get())
        val sourceFiles = ParallelLintSharding.discoverVariantSourceFiles(moduleDir, variantXml, componentKind)
        if (sourceFiles.size < ParallelLintSharding.MIN_FILES_TO_SHARD) {
            // Small module / component: run AGP's default single-JVM analysis without sharding overhead.
            runFallback(task)
            return
        }

        val lintJars = analysisTask.lintTool.classpath.files.filter(File::isFile).sortedBy(File::getAbsolutePath)
        val helperClassesDir = ParallelLintSharding.ensureShardMainCompiled(lintJars)
        if (helperClassesDir == null) {
            runFallback(task)
            return
        }

        val shards = ParallelLintSharding.partitionFiles(sourceFiles, shardCount)
        if (shards.size < 2) {
            runFallback(task)
            return
        }

        val generateArgsMethod = AndroidLintAnalysisTask::class.java
            .getDeclaredMethod("generateCommandLineArguments\$gradle_core")
            .apply { isAccessible = true }
        @Suppress("UNCHECKED_CAST")
        val baseArgs = generateArgsMethod.invoke(analysisTask) as List<String>
        val javaExec = analysisTask.lintTool.javaExecutablePath.orNull
            ?: File(System.getProperty("java.home"), "bin/java").absolutePath
        val javaMajor = analysisTask.lintTool.javaMajorVersion.orNull?.asInt() ?: 21
        val useK2Uast = analysisTask.uastInputs.useK2Uast
        val finalOutDir = analysisTask.partialResultsDirectory.get().asFile
        val variantXmlText = variantXml.readText(StandardCharsets.UTF_8)

        val shardWorkspace = Files.createTempDirectory("persona-lint-shards-${analysisTask.name}-").toFile()
        try {
            val classpathArg = (listOf(helperClassesDir) + lintJars).joinToString(File.pathSeparator) { it.absolutePath }
            val argfile = File(shardWorkspace, "classpath.argfile").apply {
                writeText("-cp\n\"$classpathArg\"\n", StandardCharsets.UTF_8)
            }
            val origPartialAttr = Regex("""partialResultsDir="([^"]*)"""").find(variantXmlText)?.groupValues?.get(1)
            if (origPartialAttr == null) {
                runFallback(task)
                return
            }

            logger.lifecycle(
                "Parallel Lint analysis ({}): {} {} files across {} shards ({}, -XX:ActiveProcessorCount={})",
                analysisTask.path,
                sourceFiles.size,
                componentKind,
                shards.size,
                shardHeapSize,
                shardCpus,
            )

            val executor = Executors.newFixedThreadPool(shards.size)
            try {
                val futures = shards.indices.map { idx ->
                    executor.submit(
                        Callable {
                            runShardProcess(
                                shardIndex = idx,
                                shardFiles = shards[idx],
                                shardWorkspace = shardWorkspace,
                                origModelDir = modelDir,
                                variantXmlName = variantXml.name,
                                variantXmlText = variantXmlText,
                                origPartialAttr = origPartialAttr,
                                baseArgs = baseArgs,
                                javaExec = javaExec,
                                javaMajor = javaMajor,
                                argfile = argfile,
                                useK2Uast = useK2Uast,
                            )
                        },
                    )
                }
                val results = futures.map { it.get() }
                val timingSummary = results.sortedBy { it.shardIndex }
                    .joinToString(", ") { "s${it.shardIndex}=${"%.1f".format(it.elapsedMs / 1000.0)}s" }
                logger.lifecycle("Parallel Lint shards completed ({}): {}", analysisTask.path, timingSummary)
                for (res in results) {
                    if (res.exitCode != 0) {
                        AndroidLintWorkAction.maybeThrowException(
                            res.exitCode,
                            analysisTask.android.get(),
                            analysisTask.fatalOnly.get(),
                            LintMode.ANALYSIS,
                            res.output.takeLast(4000),
                            analysisTask.projectInputs.lintOptions.baseline.orNull != null,
                        )
                        throw GradleException(
                            "Parallel Lint shard ${res.shardIndex} for ${analysisTask.path} failed with exit ${res.exitCode}:\n${res.output.takeLast(4000)}",
                        )
                    }
                }
                ParallelLintSharding.mergeShardOutputs(
                    shardOutDirs = results.sortedBy { it.shardIndex }.map { it.outDir },
                    targetOutDir = finalOutDir,
                    lintClasspath = lintJars,
                )
            } finally {
                executor.shutdownNow()
            }
        } finally {
            shardWorkspace.deleteRecursively()
        }
    }

    private data class ShardResult(
        val shardIndex: Int,
        val exitCode: Int,
        val outDir: File,
        val output: String,
        val elapsedMs: Long,
    )

    private fun runShardProcess(
        shardIndex: Int,
        shardFiles: List<File>,
        shardWorkspace: File,
        origModelDir: File,
        variantXmlName: String,
        variantXmlText: String,
        origPartialAttr: String,
        baseArgs: List<String>,
        javaExec: String,
        javaMajor: Int,
        argfile: File,
        useK2Uast: Boolean,
    ): ShardResult {
        val shardDir = File(shardWorkspace, "shard-$shardIndex").apply { mkdirs() }
        val shardModelDir = File(shardDir, "model").apply { mkdirs() }
        val shardOutDir = File(shardDir, "out").apply { mkdirs() }
        val shardCacheDir = File(shardDir, "cache").apply { mkdirs() }
        for (file in origModelDir.listFiles().orEmpty()) {
            if (file.name != variantXmlName && file.isFile) {
                Files.copy(file.toPath(), File(shardModelDir, file.name).toPath(), StandardCopyOption.REPLACE_EXISTING)
            }
        }
        val rewrittenVariantXml = variantXmlText.replace(
            """partialResultsDir="$origPartialAttr"""",
            """partialResultsDir="${shardOutDir.absolutePath}"""",
        )
        File(shardModelDir, variantXmlName).writeText(rewrittenVariantXml, StandardCharsets.UTF_8)

        val subsetFile = File(shardDir, "subset.txt").apply {
            writeText(shardFiles.joinToString("\n") { it.absolutePath } + "\n", StandardCharsets.UTF_8)
        }

        val shardArgs = ArrayList<String>(baseArgs.size)
        var i = 0
        while (i < baseArgs.size) {
            val arg = baseArgs[i]
            if (arg == "--lint-model" && i + 1 < baseArgs.size) {
                shardArgs.add("--lint-model")
                shardArgs.add("${shardModelDir.absolutePath};")
                i += 2
            } else if (arg == "--cache-dir" && i + 1 < baseArgs.size) {
                shardArgs.add("--cache-dir")
                // Shard 0 owns Gradle/network-cached checks (GradleDetector); keep AGP's cache dir on shard 0 while
                // isolating shards 1..N-1 to per-shard cache directories so concurrent JVMs never contend on cache files.
                shardArgs.add(if (shardIndex == 0) baseArgs[i + 1] else shardCacheDir.absolutePath)
                i += 2
            } else {
                shardArgs.add(arg)
                i += 1
            }
        }

        val cmd = ArrayList<String>().apply {
            add(javaExec)
            add("-Xmx$shardHeapSize")
            add("-XX:ActiveProcessorCount=$shardCpus")
            add("-XX:+UseParallelGC")
            add("-Djava.awt.headless=true")
            add("-Dlint.use.fir.uast=$useK2Uast")
            add("-Dpersona.lint.shardIndex=$shardIndex")
            add("-Dpersona.lint.componentKind=$componentKind")
            add("-Dpersona.lint.subsetFile=${subsetFile.absolutePath}")
            if (javaMajor >= 24) {
                add("--sun-misc-unsafe-memory-access=allow")
                add("--enable-native-access=ALL-UNNAMED")
            }
            add("@${argfile.absolutePath}")
            add("com.android.tools.lint.ParallelLintShardMain")
            addAll(shardArgs)
        }

        val startNs = System.nanoTime()
        val proc = ProcessBuilder(cmd)
            .redirectErrorStream(true)
            .start()
        val output = proc.inputStream.bufferedReader(StandardCharsets.UTF_8).use { it.readText() }
        val exitCode = proc.waitFor()
        val elapsedMs = (System.nanoTime() - startNs) / 1_000_000L
        return ShardResult(shardIndex, exitCode, shardOutDir, output, elapsedMs)
    }

    private fun runFallback(task: Task) {
        for (action in fallbackActions) {
            action.execute(task)
        }
    }
}
