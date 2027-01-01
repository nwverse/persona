package com.android.tools.lint;

import com.android.tools.lint.client.api.LintDriver;
import com.android.tools.lint.client.api.LintRequest;
import com.android.tools.lint.client.api.UastParser;
import com.android.tools.lint.detector.api.JavaContext;
import com.android.tools.lint.detector.api.LintModelModuleProject;
import com.android.tools.lint.detector.api.Project;
import com.android.tools.lint.model.LintModelVariant;
import java.io.File;
import java.lang.reflect.Constructor;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Collection;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Set;

/**
 * Runs Android Lint's --analyze-only on a deterministic file shard of the root project
 * by overriding Project.getUastSourceList(driver, main) so:
 *  - FirUastEnvironment still receives 100% of javaSourceFolders / testSourceFolders for exact K2 FIR resolution.
 *  - Project.getSubset() stays null so LintDriver executes full project-level analysis without IDE subset skips.
 *  - Shard 0 runs all non-sharded checks (resources, manifest, build scripts, generated sources, proguard, toml,
 *    properties, and classfiles) plus its LPT-balanced slice of source files.
 *  - Shards 1..N-1 run their LPT-balanced slice of source files (preserving javaClassFolders so classfile checks do
 *    not emit a spurious "No .class files were found" LintError) and emit partial results for deterministic merging.
 */
public class ParallelLintShardMain {
    public static void main(String[] args) throws Exception {
        int shardIndex = Integer.parseInt(System.getProperty("persona.lint.shardIndex", "0"));
        String componentKind = System.getProperty("persona.lint.componentKind", "main");
        String subsetFile = System.getProperty("persona.lint.subsetFile", "");
        Set<File> allowedSources = new HashSet<>();
        if (!subsetFile.isEmpty()) {
            for (String line : Files.readAllLines(Path.of(subsetFile), StandardCharsets.UTF_8)) {
                String trimmed = line.trim();
                if (!trimmed.isEmpty()) {
                    allowedSources.add(new File(trimmed).getCanonicalFile());
                }
            }
        }

        Main main = new Main();
        Class<?> argStateClass = Class.forName("com.android.tools.lint.Main$ArgumentState");
        Constructor<?> argStateCtor = argStateClass.getDeclaredConstructor();
        argStateCtor.setAccessible(true);
        Object argState = argStateCtor.newInstance();

        Field flagsField = Main.class.getDeclaredField("flags");
        flagsField.setAccessible(true);
        LintCliFlags flags = (LintCliFlags) flagsField.get(main);

        Method getClientId = Main.class.getDeclaredMethod("getClientId", String[].class);
        getClientId.setAccessible(true);
        String clientId = (String) getClientId.invoke(null, (Object) args);

        Main.MainLintClient client = main.new MainLintClient(flags, (Main.ArgumentState) argState, clientId);

        Method parseArgs = Main.class.getDeclaredMethod(
            "parseArguments", String[].class, LintCliClient.class, argStateClass);
        parseArgs.setAccessible(true);
        int parseCode = (int) parseArgs.invoke(main, args, client, argState);
        if (parseCode != 100) {
            System.exit(parseCode);
        }

        Method initPathVars = Main.class.getDeclaredMethod(
            "initializePathVariables", argStateClass, LintCliClient.class);
        initPathVars.setAccessible(true);
        initPathVars.invoke(main, argState, client);

        Method initConfigs = Main.class.getDeclaredMethod(
            "initializeConfigurations", LintCliClient.class, argStateClass);
        initConfigs.setAccessible(true);
        initConfigs.invoke(main, client, argState);

        Method initReporters = Main.class.getDeclaredMethod(
            "initializeReporters", LintCliClient.class, argStateClass);
        initReporters.setAccessible(true);
        int repCode = (int) initReporters.invoke(main, client, argState);
        if (repCode != 100) {
            System.exit(repCode);
        }

        Method createReq = Main.class.getDeclaredMethod(
            "createLintRequest", LintCliClient.class, argStateClass);
        createReq.setAccessible(true);
        LintRequest request = (LintRequest) createReq.invoke(null, client, argState);

        if (!allowedSources.isEmpty()) {
            Collection<Project> origProjects = request.getProjects();
            if (origProjects != null && origProjects.size() == 1) {
                Project orig = origProjects.iterator().next();
                if (orig instanceof LintModelModuleProject) {
                    LintModelModuleProject modProj = (LintModelModuleProject) orig;
                    LintModelVariant variant = modProj.getBuildVariant();
                    if (variant != null) {
                        ShardedLintModelModuleProject wrapped = new ShardedLintModelModuleProject(
                            client,
                            modProj.getDir(),
                            modProj.getReferenceDir(),
                            variant,
                            shardIndex,
                            componentKind,
                            allowedSources
                        );
                        wrapped.isGradleRootHolder = modProj.isGradleRootHolder;
                        for (Project lib : modProj.getDirectLibraries()) {
                            wrapped.addDirectLibrary(lib);
                        }
                        request.setProjects(Collections.singletonList(wrapped));
                    }
                }
            }
        }

        Method runMethod = Main.class.getDeclaredMethod(
            "run", LintCliClient.class, LintRequest.class, argStateClass);
        runMethod.setAccessible(true);
        int rc = (int) runMethod.invoke(main, client, request, argState);
        System.exit(rc);
    }

    private static final class ShardedLintModelModuleProject extends LintModelModuleProject {
        private final int shardIndex;
        private final String componentKind;
        private final Set<File> allowedSources;

        ShardedLintModelModuleProject(
            LintCliClient client,
            File dir,
            File referenceDir,
            LintModelVariant variant,
            int shardIndex,
            String componentKind,
            Set<File> allowedSources
        ) {
            super(client, dir, referenceDir, variant, null);
            this.shardIndex = shardIndex;
            this.componentKind = componentKind;
            this.allowedSources = allowedSources;
        }

        @Override
        public UastParser.UastSourceList getUastSourceList(LintDriver driver, Project main) {
            try {
                Method findUast = LintDriver.class.getDeclaredMethod("findUastSources", Project.class, Project.class);
                findUast.setAccessible(true);
                UastParser.UastSourceList full = (UastParser.UastSourceList) findUast.invoke(driver, this, main);
                List<JavaContext> src = "unitTest".equals(componentKind)
                    ? (shardIndex == 0 ? full.getSrcContexts() : Collections.emptyList())
                    : filterContexts(full.getSrcContexts());
                List<JavaContext> test = "unitTest".equals(componentKind)
                    ? filterContexts(full.getTestContexts())
                    : (shardIndex == 0 ? full.getTestContexts() : Collections.emptyList());
                List<JavaContext> fixtures = shardIndex == 0
                    ? full.getTestFixturesContexts() : Collections.emptyList();
                List<JavaContext> generated = shardIndex == 0
                    ? full.getGeneratedContexts() : Collections.emptyList();
                List<JavaContext> gradleKts = shardIndex == 0
                    ? full.getGradleKtsContexts() : Collections.emptyList();
                return new UastParser.UastSourceList(
                    full.getParser(),
                    src,
                    test,
                    fixtures,
                    generated,
                    gradleKts
                );
            } catch (Exception e) {
                throw new RuntimeException("Failed to shard UastSourceList", e);
            }
        }

        private List<JavaContext> filterContexts(List<JavaContext> contexts) throws Exception {
            List<JavaContext> out = new ArrayList<>();
            for (JavaContext ctx : contexts) {
                if (allowedSources.contains(ctx.file.getCanonicalFile())) {
                    out.add(ctx);
                }
            }
            return out;
        }

        @Override
        public List<File> getResourceFolders() {
            return shardIndex == 0 ? super.getResourceFolders() : Collections.emptyList();
        }

        @Override
        public List<File> getGeneratedResourceFolders() {
            return shardIndex == 0 ? super.getGeneratedResourceFolders() : Collections.emptyList();
        }

        @Override
        public List<File> getAssetFolders() {
            return shardIndex == 0 ? super.getAssetFolders() : Collections.emptyList();
        }

        @Override
        public List<File> getGradleBuildScripts() {
            return shardIndex == 0 ? super.getGradleBuildScripts() : Collections.emptyList();
        }

        @Override
        public List<File> getProguardFiles() {
            return shardIndex == 0 ? super.getProguardFiles() : Collections.emptyList();
        }

        @Override
        public List<File> getPropertyFiles() {
            return shardIndex == 0 ? super.getPropertyFiles() : Collections.emptyList();
        }

        @Override
        public List<File> getTomlFiles() {
            return shardIndex == 0 ? super.getTomlFiles() : Collections.emptyList();
        }
    }
}
