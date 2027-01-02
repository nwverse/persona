"""Isolated Git, process and history fixtures for Web development updates."""
import contextlib
import errno
import fcntl
import gzip
import hashlib
import importlib.util
import io
import json
import os
import random
import shutil
import signal
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("webdev", ROOT / "server/internal/update/webdev.py")
webdev = importlib.util.module_from_spec(spec)
spec.loader.exec_module(webdev)


class ProtocolFloorParsing(unittest.TestCase):
    def test_reads_the_three_constants(self):
        text = """package proto

const (
\tProtocol          = 1
\tMinClientProtocol = 2
\tMinAppBuild       = 0
)
"""
        self.assertEqual(webdev.parse_protocol_floors(text),
                         {"protocol": 1, "min_client_protocol": 2, "min_app_build": 0})

    def test_accepts_go_integer_literal_forms(self):
        text = "Protocol = 0x10\nMinClientProtocol = 0o10\nMinAppBuild = 0b1010\n"
        self.assertEqual(webdev.parse_protocol_floors(text),
                         {"protocol": 16, "min_client_protocol": 8, "min_app_build": 10})

    def test_ignores_expressions_negatives_and_other_names(self):
        text = """const (
\tProtocol = proto.Major + 1
\tMinClientProtocol = -3
\tMinAppBuild = 9_000
\tOther = 7
\tProtocol = 42
)
"""
        # Only the last plain literal for a recognized name wins; expressions
        # and negatives are skipped without failing the whole read.
        self.assertEqual(webdev.parse_protocol_floors(text),
                         {"protocol": 42, "min_app_build": 9000})

    def test_empty_or_garbage_yields_no_floors(self):
        self.assertEqual(webdev.parse_protocol_floors(""), {})
        self.assertEqual(webdev.parse_protocol_floors("not go at all\nProtocol = x\n"), {})

    def test_rejects_expression_suffixes_and_accepts_trailing_comments(self):
        # A leading literal must not be truncated from a larger expression.
        self.assertEqual(webdev.parse_protocol_floors("MinClientProtocol = 2 + 1\n"), {})
        self.assertEqual(webdev.parse_protocol_floors("Protocol = 1 << 1\n"), {})
        self.assertEqual(webdev.parse_protocol_floors("Protocol = 2, extra\n"), {})
        # A pure literal with an end-of-line comment still parses.
        self.assertEqual(webdev.parse_protocol_floors("Protocol = 3 // comment\n"),
                         {"protocol": 3})
        self.assertEqual(webdev.parse_protocol_floors("Protocol = 3 /* block */\n"),
                         {"protocol": 3})
        # The three constants with trailing comments all resolve.
        text = "Protocol = 1 // p\nMinClientProtocol = 2 /* c */\nMinAppBuild = 0\n"
        self.assertEqual(webdev.parse_protocol_floors(text),
                         {"protocol": 1, "min_client_protocol": 2, "min_app_build": 0})


class ProtocolFloorResolve(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="persona-protocol-resolve-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.repo = self.root / "remote"
        self.repo.mkdir()
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                   GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@example.com",
                   GIT_COMMITTER_NAME="Fixture", GIT_COMMITTER_EMAIL="fixture@example.com")
        subprocess.run(["git", "init", "-q", "-b", "main"], cwd=self.repo, env=env, check=True)
        self.env = env

    def git(self, *args):
        return subprocess.check_output(["git", "-C", str(self.repo), *args], text=True,
                                       env=self.env, stderr=subprocess.DEVNULL).strip()

    def commit_protocol(self, content):
        path = self.repo / "server/internal/proto/features_protocol.go"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content)
        self.git("add", ".")
        self.git("commit", "-q", "-m", "protocol")
        return self.git("rev-parse", "HEAD")

    def resolve(self):
        repository = patch.object(webdev, "REPOSITORY", self.repo.as_uri())
        repository.start()
        self.addCleanup(repository.stop)
        work = self.root / "resolve"
        work.mkdir()
        return webdev.resolve({"work": str(work)})

    def test_resolve_attaches_valid_floors(self):
        self.commit_protocol("""package proto
const (
\tProtocol = 3
\tMinClientProtocol = 2
\tMinAppBuild = 9
)
""")
        selected = self.resolve()
        self.assertEqual(selected["protocol"], 3)
        self.assertEqual(selected["min_client_protocol"], 2)
        self.assertEqual(selected["min_app_build"], 9)

    def test_resolve_omits_floors_when_file_absent(self):
        (self.repo / "readme").write_text("no protocol file")
        self.git("add", ".")
        self.git("commit", "-q", "-m", "without protocol")
        selected = self.resolve()
        self.assertNotIn("protocol", selected)
        self.assertNotIn("min_client_protocol", selected)
        self.assertNotIn("min_app_build", selected)

    def test_resolve_omits_unparseable_values(self):
        self.commit_protocol("""package proto
const (
\tProtocol = someExpression
\tMinClientProtocol = -1
\tMinAppBuild = 9
)
""")
        selected = self.resolve()
        self.assertNotIn("protocol", selected)
        self.assertNotIn("min_client_protocol", selected)
        self.assertEqual(selected["min_app_build"], 9)


class DevelopmentFixtures(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="persona-web-dev-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.bin = self.root / "tools"
        self.bin.mkdir()
        self.env = patch.dict(os.environ, {"PATH": str(self.bin) + os.pathsep + os.environ["PATH"],
                                          "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull})
        self.env.start()
        self.addCleanup(self.env.stop)
        self.nice = self.enterContext(patch.object(os, "nice", create=True))

    def tool(self, name, source):
        path = self.bin / name
        path.write_text("#!" + sys.executable + " -BS\n" + source)
        path.chmod(0o755)
        return str(path)

    def git(self, *args, cwd=None):
        return subprocess.check_output(["git", "-C", str(cwd or self.repo), *args], text=True, stderr=subprocess.DEVNULL).strip()

    def build_fixture(self):
        self.repo = self.root / "remote"
        self.repo.mkdir()
        self.git("init", "-b", "main")
        self.git("config", "user.name", "Fixture")
        self.git("config", "user.email", "fixture@example.com")
        self.inputs = {
            "server/build-tags.txt": "public", "web/package.json": "{}", "config.example.json": "{}",
            "server/internal/upgrade/hub-preflight.json": "not a compiled declaration",
            "scripts/privacy_check.py": (ROOT / "scripts/privacy_check.py").read_text(),
            "sdk/go/go.mod": "module example.com/fixture", "extensions/imessage/go.mod": "module example.com/imessage",
            "browser-extension/runtime-files.json": "[]",
            "spec/desktop-bridge.d.ts": "export {}", "spec/fixtures/example.json": "{}",
            "schema/configuration/example.json": "{}", "schema/extension/view.schema.json": "{}",
            "integrations/runtime-sdk/index.js": "export {}", "integrations/claude-code-plugin/plugin.json": "{}",
        }
        self.omitted = {f"{name}/unused": name for name in ("apple", "android", "harmony", "native", "docs")}
        self.omitted["sdk/examples/sample/go.mod"] = "module example.com/sample"
        self.omitted["extensions/other/go.mod"] = "module example.com/other"
        for relative, content in (self.inputs | self.omitted).items():
            file = self.repo / relative
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_text(content)
        self.git("add", ".")
        self.git("commit", "-m", "First fixture")
        (self.repo / "earlier").write_text("previous history")
        self.git("add", ".")
        self.git("commit", "-m", "Selected fixture")
        repository = patch.object(webdev, "REPOSITORY", self.repo.as_uri())
        repository.start()
        self.addCleanup(repository.stop)
        self.trace = self.root / "compile.jsonl"
        os.environ["FIXTURE_TRACE"] = str(self.trace)
        self.addCleanup(os.environ.pop, "FIXTURE_TRACE", None)
        fixture = '''import json, os, pathlib, subprocess, sys, time
args = sys.argv[1:]
with open(os.environ['FIXTURE_TRACE'], 'a') as log: log.write(json.dumps([pathlib.Path(sys.argv[0]).name, args])+'\\n')
program = pathlib.Path(sys.argv[0]).name
if program == 'npm' and args == ['run', 'build:development'] and pathlib.Path.cwd().name == 'web':
    subprocess.check_call([sys.executable, '../scripts/privacy_check.py'])
    pathlib.Path('dist').mkdir(); pathlib.Path('dist/index.html').write_text('fixture web')
if program == 'node':
    if any(arg.endswith('typecheck.mjs') for arg in args):
        role = 'typecheck'
    elif any(arg.endswith('heap.mjs') for arg in args) and 'vite' in args:
        role = 'vite'
    else:
        role = None
    overlap_dir = os.environ.get('FIXTURE_OVERLAP_DIR')
    directory = pathlib.Path(overlap_dir) if role and overlap_dir else None
    started = time.monotonic() if directory is not None else None
    if directory is not None:
        # Rendezvous at entry: the peer only needs its marker, which is written before any work, so a serial run
        # deadlocks here and fails instead of relying on wall-clock thresholds (#52574).
        directory.mkdir(parents=True, exist_ok=True)
        (directory / (role + '.ready')).write_text(str(os.getpid()), encoding='utf-8')
        peer = 'vite' if role == 'typecheck' else 'typecheck'
        deadline = time.monotonic() + 20
        peer_ready = directory / (peer + '.ready')
        while time.monotonic() < deadline and not peer_ready.exists():
            time.sleep(0.01)
        if not peer_ready.exists():
            raise SystemExit(role + ' never observed ' + peer + ' running')
    if role == 'typecheck':
        subprocess.check_call([sys.executable, '../scripts/privacy_check.py'])
        if os.environ.get('FIXTURE_TYPECHECK_SLEEP'):
            time.sleep(float(os.environ['FIXTURE_TYPECHECK_SLEEP']))
    if role == 'vite':
        pathlib.Path('dist').mkdir(exist_ok=True)
        pathlib.Path('dist/index.html').write_text('fixture web', encoding='utf-8')
        if os.environ.get('FIXTURE_VITE_SLEEP'):
            time.sleep(float(os.environ['FIXTURE_VITE_SLEEP']))
    if directory is not None:
        with open(directory / 'timings.jsonl', 'a', encoding='utf-8') as log:
            log.write(json.dumps({'role': role, 'started': started,
                                  'rendezvous': time.monotonic(),
                                  'finished': time.monotonic()}) + '\\n')
    if os.environ.get('FIXTURE_NODE_SLEEP'):
        time.sleep(float(os.environ['FIXTURE_NODE_SLEEP']))
if program == 'go' and args[0] == 'build':
    output = pathlib.Path(args[args.index('-o')+1])
    if os.environ.get('FIXTURE_FAIL_OUTPUT') and output.name == os.environ['FIXTURE_FAIL_OUTPUT']:
        sys.exit(3)
    if os.environ.get('FIXTURE_GO_SLEEP'):
        time.sleep(float(os.environ['FIXTURE_GO_SLEEP']))
    if output.name == 'personad-linux-amd64':
        declaration = {"protocol": 3, "min_client_protocol": 2, "min_app_build": 9,
                       "hub_preflight": {"format": 1, "client": {"min_client_protocol": 2, "min_app_build": 9}}}
        output.write_text('#!/bin/sh\\n[ "$*" = "hub preflight --export" ] || exit 2\\necho ' + repr(json.dumps(declaration)) + '\\n')
        output.chmod(0o700)
    else:
        output.write_text(subprocess.check_output(['git','rev-parse','HEAD'], text=True))
if args == ['tool', 'dist', 'list']:
    print('linux/amd64', 'linux/riscv64', 'darwin/arm64', 'windows/amd64', sep=chr(10))
'''
        self.tool("go", fixture)
        self.tool("npm", fixture)
        self.tool("node", fixture)

    def assert_fast_gzip(self, path, expected_hash):
        data = path.read_bytes()
        self.assertEqual(hashlib.sha256(data).hexdigest(), expected_hash)
        self.assertEqual(data[8], 4, f"{path.name} should use the fastest gzip level (XFL)")
        return gzip.decompress(data)

    def test_project_main_and_fixed_compile_candidate(self):
        self.build_fixture()
        resolve_work = self.root/"resolve"
        resolve_work.mkdir()
        selected = webdev.resolve({"work": str(resolve_work)})
        self.assertEqual(selected["branch"], "main")
        self.assertEqual(selected["updated_at"], self.git("show", "-s", "--format=%cI", selected["commit"]))
        (self.repo / "newer").write_text("remote advanced after checking")
        self.git("add", ".")
        self.git("commit", "-m", "Second fixture")
        work = self.root / "build"
        work.mkdir()
        events = []
        with patch.object(webdev, "HISTORY_LIMIT", 1), patch.object(sys, "platform", "linux"):
            built = webdev.build({"platforms":["linux-amd64", "linux-riscv64", "darwin-arm64"],
                                  "manager_platforms":["windows-amd64"], "work":str(work), "candidate":selected,
                                  "version":"web-dev-fixture", "build":202611130001, "platform":"linux-amd64"},
                                 webdev.Progress("building", events.append))
        self.assertEqual(list(dict.fromkeys(event["step"] for event in events)),
                         ["fetch", "npm_install", "web_build", "runtime_packages", "go_build", "manifest"])
        go_events = [event for event in events if event["step"] == "go_build" and "item_total" in event]
        self.assertTrue(go_events)
        for event in go_events:
            self.assertEqual(event["item_total"], 11)
            self.assertGreaterEqual(event["item_done"], 0)
            if event.get("item_label"):
                self.assertRegex(event["item_label"],
                                 r"^(personad|persona-node|persona-manager|persona-hub) \([a-z0-9]+-[a-z0-9]+\)$")
        self.assertEqual(go_events[-1]["item_done"], 11)
        self.assertEqual(go_events[-1].get("item_label", ""), "")
        self.assertNotIn(str(self.root), json.dumps(events))
        self.assertEqual(built["ancestors"], [selected["commit"]])
        self.assertEqual(subprocess.check_output(["git", "-C", str(work/"source"), "rev-list", "--count", "HEAD"], text=True).strip(), "1")
        self.assertEqual((work / "persona-hub-linux-amd64").read_text().strip(), selected["commit"])
        self.assertNotEqual(selected["commit"], self.git("rev-parse", "HEAD"))
        self.assertEqual({p.name for p in Path(built["artifacts"]).glob("*.gz")}, {
            "personad-linux-amd64.gz", "personad-darwin-arm64.gz", "personad-windows-amd64.exe.gz",
            "persona-node-linux-amd64.gz", "persona-node-darwin-arm64.gz", "persona-node-windows-amd64.exe.gz",
            "persona-manager-linux-amd64.gz", "persona-manager-windows-amd64.exe.gz",
            "personad-linux-riscv64.gz", "persona-node-linux-riscv64.gz",
            "persona-hub-linux-amd64.gz"})
        artifacts = Path(built["artifacts"])
        manifest = json.loads((artifacts / "manifest.json").read_text())
        self.assertEqual(set(manifest["programs"]["persona-manager"]), {"linux-amd64", "windows-amd64"})
        self.assertEqual(set(manifest["programs"]["persona-hub"]), {"linux-amd64"})
        self.assertEqual(set(manifest["files"]), set(manifest["nodes"]["persona-node"]))
        self.assertEqual((manifest["protocol"], manifest["min_client_protocol"], manifest["min_app_build"]), (3, 2, 9))
        self.assertEqual(manifest["hub_preflight"], {"format": 1, "client": {"min_client_protocol": 2, "min_app_build": 9}})
        self.assertEqual((manifest["commit"], manifest["version"], manifest["build"]),
                         (selected["commit"], "web-dev-fixture", 202611130001))
        for files in (manifest["files"], *manifest["nodes"].values(), *manifest["programs"].values()):
            for entry in files.values():
                archive = artifacts / entry["name"]
                self.assertEqual(entry["size"], archive.stat().st_size)
                unpacked = self.assert_fast_gzip(archive, entry["sha256"])
                self.assertEqual(unpacked, (work / archive.stem).read_bytes())
                self.assertEqual(entry["binary_sha256"], hashlib.sha256(unpacked).hexdigest())
        commands = [json.loads(line) for line in self.trace.read_text().splitlines()]
        self.assertFalse(any("test" in args or "vet" in args for _, args in commands))
        go_builds = [args for program, args in commands if program == "go" and args[:1] == ["build"]]
        self.assertTrue(go_builds)
        for args in go_builds:
            flags = args[args.index("-ldflags") + 1]
            self.assertIn(f"-X main.commitTime={selected['updated_at']}", flags)
        npm_commands = [args for program, args in commands if program == "npm"]
        node_commands = [args for program, args in commands if program == "node"]
        self.assertIn(["run", "pake:build"], npm_commands)
        self.assertTrue(any(args[:2] == ["scripts/typecheck.mjs", "--src-only"] for args in node_commands))
        self.assertTrue(any(any("heap.mjs" in arg for arg in args) and "vite" in args
                            for args in node_commands))
        self.assertTrue(any(any("build-subapps.mjs" in arg for arg in args)
                            for args in node_commands))
        self.assertFalse(any(args == ["run", "build:development"] for args in npm_commands))
        self.git("branch", "-m", "other")
        with self.assertRaisesRegex(ValueError, "project main branch"):
            webdev.resolve({"work": str(resolve_work)})

    def build_head(self, name):
        work = self.root / name
        work.mkdir()
        commit = self.git("rev-parse", "HEAD")
        built = webdev.build({"platforms": [], "work": str(work), "candidate": {"commit": commit},
                              "version": "web-dev-fixture", "build": 202611130001, "platform": "linux-amd64"})
        expected = self.git("rev-list", f"--max-count={webdev.HISTORY_LIMIT}", commit).splitlines()
        self.assertEqual(built["ancestors"], expected)
        self.assertEqual((work / "persona-hub-linux-amd64").read_text().strip(), commit)
        return work / "source"

    @patch.object(webdev, "HISTORY_LIMIT", 2)
    def test_build_reuses_sparse_cache_and_advances_history(self):
        self.build_fixture()
        self.git("config", "uploadpack.allowFilter", "true")
        self.git("config", "uploadpack.allowAnySHA1InWant", "true")
        first = self.build_head("build-first")
        cache = self.root / "repo-cache.git"
        self.assertEqual(self.git("rev-parse", "--is-bare-repository", cwd=cache), "true")
        self.assertEqual(self.git("rev-parse", "--is-inside-work-tree", cwd=first), "true")
        self.assertEqual(self.git("config", "core.sparseCheckout", cwd=first), "true")
        self.assertEqual(self.git("config", "core.sparseCheckoutCone", cwd=first), "true")
        for path, content in self.inputs.items():
            self.assertEqual((first / path).read_text(), content)
        objects = self.git("cat-file", "--batch-all-objects", "--batch-check=%(objectname)", cwd=cache).splitlines()
        for path in self.omitted:
            self.assertFalse((first / path).exists())
            self.assertNotIn(self.git("rev-parse", "HEAD:" + path), objects)
        (first / "web/node_modules").mkdir()
        (first / "server/build-tags.txt").write_text("dirty")
        (self.repo / "web/package.json").write_text('{"version":"2"}')
        self.git("commit", "-am", "Advance main")
        packets = self.root / "fetch.trace"
        with patch.dict(os.environ, GIT_TRACE_PACKET=str(packets)):
            second = self.build_head("build-second")
        self.assertEqual((second / "web/package.json").read_text(), '{"version":"2"}')
        self.assertEqual((second / "server/build-tags.txt").read_text(), "public")
        self.assertFalse((second / "web/node_modules").exists())
        trace = packets.read_text()
        self.assertIn("have " + self.git("rev-parse", "HEAD^"), trace)
        self.assertNotIn("want " + self.git("rev-parse", "HEAD:server/build-tags.txt"), trace)

    def test_sparse_build_checks_privacy_of_materialized_inputs(self):
        self.build_fixture()
        config = self.root / "config"
        (config / "persona").mkdir(parents=True)
        (config / "persona/private-words.txt").write_text("fixtureprivateword\n")
        (self.repo / "web/package.json").write_text('{"name":"fixtureprivateword"}')
        self.git("commit", "-am", "Add a private build input")
        with patch.dict(os.environ, XDG_CONFIG_HOME=str(config)), self.assertRaises(subprocess.CalledProcessError) as failed:
            self.build_head("build-private")
        self.assertEqual(failed.exception.cmd, ["node", "scripts/typecheck.mjs", "--src-only"])

    @patch.object(webdev, "HISTORY_LIMIT", 1)
    def test_fetch_failure_preserves_warm_cache(self):
        self.build_fixture()
        self.git("config", "uploadpack.allowFilter", "true")
        self.git("config", "uploadpack.allowAnySHA1InWant", "true")
        commit = self.git("rev-parse", "HEAD")
        work = self.root / "first"
        work.mkdir()
        webdev.prepare_source(work, commit)
        shutil.rmtree(work)
        self.repo.rename(self.root / "offline")
        work = self.root / "second"
        work.mkdir()
        with self.assertRaises(subprocess.CalledProcessError) as failed:
            webdev.prepare_source(work, commit)
        self.assertIn("fetch", failed.exception.cmd)
        cache = self.root / "repo-cache.git"
        self.assertEqual(self.git("rev-parse", "--verify", "refs/heads/candidate", cwd=cache), commit)

    def test_build_replaces_invalid_and_broken_cache(self):
        self.build_fixture()
        cache = self.root / "repo-cache.git"
        self.git("init", str(cache))
        source = self.build_head("build-invalid")
        self.assertEqual(self.git("rev-parse", "--is-bare-repository", cwd=cache), "true")
        shutil.rmtree(source.parent)
        (cache / "shallow").write_text("corrupt\n")
        self.build_head("build-recovered")
        self.assertEqual(self.git("rev-parse", "--is-bare-repository", cwd=cache), "true")
        self.assertEqual(self.git("rev-parse", "--verify", "refs/heads/candidate", cwd=cache),
                         self.git("rev-parse", "HEAD"))

    def test_build_priority_is_best_effort(self):
        self.build_fixture()
        self.nice.side_effect = PermissionError("priority change denied")
        self.build_head("denied")
        self.nice.assert_called_once_with(10)
        with patch.object(os, "nice", None):
            self.build_head("unsupported")

    def test_build_log_records_stage_and_target_timings(self):
        self.build_fixture()
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.build_head("timings")
        log = output.getvalue()
        for label in ("fetch", "npm_install", "web_typecheck", "web_pake", "web_vite", "web_subapps",
                      "runtimepkg_generate", "runtime_packages", "web_precompress",
                      "target:personad-linux-amd64", "build_total"):
            self.assertIn(f"development build timing: {label} ", log)

    def test_node_memory_cap_and_binary_path_are_configured(self):
        env = webdev.node_build_environment({"NODE_OPTIONS": "--max-old-space-size=8192 --foo=bar"})
        self.assertIn("--max-old-space-size=6144", env["NODE_OPTIONS"])
        self.assertIn("--foo=bar", env["NODE_OPTIONS"])
        self.assertNotIn("8192", env["NODE_OPTIONS"])
        web_env = webdev.web_build_environment(env, self.root / "web")
        self.assertTrue(web_env["PATH"].startswith(str(self.root / "web" / "node_modules" / ".bin") + os.pathsep))
        self.assertLessEqual(webdev.target_worker_count(), webdev.BUILD_TARGET_WORKERS)

    def test_web_build_memory_gate(self):
        gib = 1024 ** 3
        with patch.object(webdev, "physical_memory_bytes", return_value=16 * gib):
            self.assertFalse(webdev.web_build_overlaps())
        with patch.object(webdev, "physical_memory_bytes", return_value=24 * gib):
            self.assertTrue(webdev.web_build_overlaps())
        with patch.object(webdev, "physical_memory_bytes", return_value=32 * gib):
            self.assertTrue(webdev.web_build_overlaps())
        with patch.object(webdev, "physical_memory_bytes", return_value=None):
            self.assertFalse(webdev.web_build_overlaps())

    def test_web_build_serializes_on_low_memory(self):
        active = 0
        max_active = 0
        labels = []
        lock = threading.Lock()

        def fake_run(label, argv, **kwargs):
            nonlocal active, max_active
            with lock:
                active += 1
                max_active = max(max_active, active)
                labels.append(label)
            time.sleep(0.05)
            with lock:
                active -= 1
            return b""

        class FakePool:
            def __init__(self):
                self.failed = threading.Event()
                self.error = None

            def fail(self, error):
                self.error = error
                self.failed.set()

        with patch.object(webdev, "run_timed", side_effect=fake_run):
            webdev.run_web_build(self.root / "web", {}, webdev.ProcessRegistry(), FakePool(), parallel=False)
        self.assertEqual(max_active, 1)
        self.assertEqual(labels, ["web_pake", "web_typecheck", "web_vite", "web_subapps"])

    def test_web_build_overlaps_on_large_memory(self):
        active = 0
        max_active = 0
        lock = threading.Lock()

        def fake_run(label, argv, **kwargs):
            nonlocal active, max_active
            with lock:
                active += 1
                max_active = max(max_active, active)
            if label in ("web_typecheck", "web_vite"):
                time.sleep(0.2)
            with lock:
                active -= 1
            return b""

        class FakePool:
            def __init__(self):
                self.failed = threading.Event()
                self.error = None

            def fail(self, error):
                self.error = error
                self.failed.set()

        with patch.object(webdev, "run_timed", side_effect=fake_run):
            webdev.run_web_build(self.root / "web", {}, webdev.ProcessRegistry(), FakePool(), parallel=True)
        # The lock-protected peak concurrency is the deterministic overlap proof; no wall-clock bound.
        self.assertGreaterEqual(max_active, 2)

    def test_early_go_waits_for_web_on_low_memory(self):
        root = self.root / "pool-low-memory"
        root.mkdir()
        artifacts = root / "artifacts"
        artifacts.mkdir()
        server = root / "server"
        server.mkdir()
        target = ("persona-node", "linux-amd64", "linux", "amd64")
        pool = webdev.TargetBuildPool(
            [target], server, {}, "public", "", {}, root, artifacts,
            webdev.Progress("building"), 1, 1, webdev.ProcessRegistry(), False)
        started = threading.Event()
        with patch.object(pool, "build_target", side_effect=lambda target: started.set()):
            pool.start()
            try:
                pool.runtime_ready.set()
                self.assertFalse(started.wait(0.2))
                pool.web_ready.set()
                self.assertTrue(started.wait(2))
            finally:
                pool.runtime_ready.set()
                pool.web_ready.set()
                pool.join()

    def test_early_go_overlaps_web_on_large_memory(self):
        root = self.root / "pool-large-memory"
        root.mkdir()
        artifacts = root / "artifacts"
        artifacts.mkdir()
        server = root / "server"
        server.mkdir()
        target = ("persona-node", "linux-amd64", "linux", "amd64")
        pool = webdev.TargetBuildPool(
            [target], server, {}, "public", "", {}, root, artifacts,
            webdev.Progress("building"), 1, 1, webdev.ProcessRegistry(), True)
        started = threading.Event()
        with patch.object(pool, "build_target", side_effect=lambda target: started.set()):
            pool.runtime_ready.set()
            pool.start()
            try:
                self.assertTrue(started.wait(2))
            finally:
                pool.web_ready.set()
                pool.join()

    def test_optional_platform_build_failure_is_skipped(self):
        self.build_fixture()
        commit = self.git("rev-parse", "HEAD")
        work = self.root / "optional-failure"
        work.mkdir()
        env = {"FIXTURE_FAIL_OUTPUT": "personad-linux-riscv64"}
        with patch.dict(os.environ, env), patch.object(webdev, "HISTORY_LIMIT", 1):
            built = webdev.build({
                "platforms": ["linux-amd64", "linux-riscv64"],
                "manager_platforms": ["linux-amd64"], "work": str(work),
                "candidate": {"commit": commit}, "version": "web-dev-fixture",
                "build": 202611130001, "platform": "linux-amd64",
            }, webdev.Progress("building"))
        artifacts = Path(built["artifacts"])
        manifest = json.loads((artifacts / "manifest.json").read_text())
        self.assertNotIn("linux-riscv64", manifest["files"])
        self.assertIn("linux-riscv64", manifest["nodes"]["persona-node"])
        self.assertTrue((artifacts / "persona-node-linux-riscv64.gz").is_file())
        self.assertFalse((artifacts / "personad-linux-riscv64.gz").exists())

    def test_darwin_targets_are_signed_after_parallel_build(self):
        self.build_fixture()
        commit = self.git("rev-parse", "HEAD")
        work = self.root / "macsign"
        work.mkdir()
        runtime = self.root / "runtime"
        runtime.mkdir()
        hub = runtime / "personad"
        hub.write_bytes(b"installed hub")
        sign_log = work / "macsign-args.jsonl"
        (work / "macsign.py").write_text(
            "import json, pathlib, sys\n"
            "with open(" + repr(str(sign_log)) + ", 'a') as stream:\n"
            "    stream.write(json.dumps(sys.argv[1:]) + '\\n')\n"
        )
        with patch.object(sys, "platform", "darwin"), patch.object(webdev, "HISTORY_LIMIT", 1):
            webdev.build({
                "platforms": ["darwin-arm64"], "manager_platforms": ["darwin-arm64"],
                "work": str(work), "candidate": {"commit": commit},
                "version": "web-dev-fixture", "build": 202611130001, "platform": "linux-amd64",
                "runtime": str(runtime), "installed_hub_binary": str(hub),
            }, webdev.Progress("building"))
        signed = [json.loads(line) for line in sign_log.read_text().splitlines()]
        programs = {args[args.index("binary") + 1].split("/")[-1] for args in signed}
        self.assertEqual(programs, {
            "personad-darwin-arm64", "persona-node-darwin-arm64", "persona-manager-darwin-arm64"})
        self.assertTrue(all("--fallback" in args for args in signed))

    def test_web_failure_stops_parallel_assets(self):
        self.build_fixture()
        config = self.root / "config"
        (config / "persona").mkdir(parents=True)
        (config / "persona/private-words.txt").write_text("fixtureprivateword\n")
        (self.repo / "web/package.json").write_text('{"name":"fixtureprivateword"}')
        self.git("commit", "-am", "Add a private build input")
        started = time.monotonic()
        with patch.object(webdev, "physical_memory_bytes", return_value=32 * 1024 ** 3), \
                patch.dict(os.environ, {"XDG_CONFIG_HOME": str(config), "FIXTURE_NODE_SLEEP": "5"}), \
                self.assertRaises(subprocess.CalledProcessError):
            self.build_head("parallel-web-failure")
        self.assertLess(time.monotonic() - started, 4, "vite/pake were not cancelled after typecheck failed")
        commands = [json.loads(line) for line in self.trace.read_text().splitlines()]
        self.assertFalse(any("build-subapps.mjs" in args for _, args in commands))

    def test_typecheck_and_vite_overlap(self):
        self.build_fixture()
        work = self.root / "web-parallel"
        work.mkdir()
        commit = self.git("rev-parse", "HEAD")
        overlap_dir = self.root / "overlap"
        with patch.object(webdev, "physical_memory_bytes", return_value=32 * 1024 ** 3), \
                patch.dict(os.environ, {
                    "FIXTURE_TYPECHECK_SLEEP": "1", "FIXTURE_VITE_SLEEP": "1",
                    "FIXTURE_OVERLAP_DIR": str(overlap_dir)}):
            webdev.build({
                "platforms": [], "work": str(work), "candidate": {"commit": commit},
                "version": "web-dev-fixture", "build": 202611130001, "platform": "linux-amd64",
            }, webdev.Progress("building"))
        # The fixture processes rendezvous through their ready markers and record monotonic intervals.
        # Both markers and the overlapping intervals prove real concurrency without a wall-clock total.
        records = {}
        for line in (overlap_dir / "timings.jsonl").read_text(encoding="utf-8").splitlines():
            record = json.loads(line)
            records[record["role"]] = record
        self.assertEqual(set(records), {"typecheck", "vite"})
        typecheck = records["typecheck"]
        vite = records["vite"]
        self.assertLess(max(typecheck["started"], vite["started"]),
                        min(typecheck["finished"], vite["finished"]),
                        "typecheck and vite ran sequentially, not concurrently")
        self.assertTrue((overlap_dir / "typecheck.ready").is_file())
        self.assertTrue((overlap_dir / "vite.ready").is_file())

    def test_process_registry_terminates_child_group(self):
        process = subprocess.Popen(
            [sys.executable, "-c", "import time; time.sleep(30)"], start_new_session=True)
        registry = webdev.ProcessRegistry()
        registry.add(process)
        registry.terminate()
        self.assertIsNotNone(process.poll())

    def test_target_pool_builds_two_targets_concurrently(self):
        root = self.root / "pool"
        root.mkdir()
        artifacts = root / "artifacts"
        artifacts.mkdir()
        server = root / "server"
        server.mkdir()
        targets = [
            ("persona-node", "linux-amd64", "linux", "amd64"),
            ("persona-node", "darwin-arm64", "darwin", "arm64"),
            ("persona-node", "windows-amd64", "windows", "amd64"),
        ]
        registry = webdev.ProcessRegistry()
        pool = webdev.TargetBuildPool(
            targets, server, {}, "public", "", {}, root, artifacts,
            webdev.Progress("building"), 2, 1, registry)
        active = 0
        max_active = 0
        lock = threading.Lock()

        def fake_build(label, argv, **kwargs):
            nonlocal active, max_active
            if label.startswith("go_build:"):
                with lock:
                    active += 1
                    max_active = max(max_active, active)
                time.sleep(0.2)
                output = Path(argv[argv.index("-o") + 1])
                output.write_bytes(b"binary")
                with lock:
                    active -= 1
            return b""

        def fake_compress(source, archive):
            archive.write_bytes(b"archive")
            return "b" * 64

        def fake_digest(path):
            return "a" * 64

        with patch.object(webdev, "target_worker_count", return_value=2), \
                patch.object(webdev, "run_timed", side_effect=fake_build), \
                patch.object(webdev, "compress_program", side_effect=fake_compress), \
                patch.object(webdev, "digest", side_effect=fake_digest), \
                patch.object(sys, "platform", "linux"):
            pool.start()
            pool.runtime_ready.set()
            pool.web_ready.set()
            pool.join()
        self.assertEqual(max_active, 2)
        self.assertEqual(set(pool.results), {(program, platform) for program, platform, _, _ in targets})

    def history_fixture(self):
        runtime = self.root / "runtime"
        (runtime / "data").mkdir(parents=True)
        (runtime / "hub.json").write_text(json.dumps({"database_url":"fixture-only"}))
        (runtime / "secret.key").write_bytes(b"fixture-key")
        (runtime / "data/history.txt").write_text("synthetic history")
        (runtime / "web").mkdir()
        (runtime / "web/index.html").write_bytes(b"saved web override")
        binary = self.root / "personad"
        binary.write_bytes(b"fixture installed program")
        database = self.root / "database.json"
        database.write_text('{"messages":["synthetic history"]}')
        # Pin the legacy codec for tests that inspect gzip headers directly.
        self.tool("zstd", "raise SystemExit(1)\n")
        self.env_db = patch.dict(os.environ, {"FIXTURE_DB":str(database)})
        self.env_db.start()
        self.addCleanup(self.env_db.stop)
        # The exported point is a copy made while writers are paused. Only the dump reads it.
        self.tool("psql", f"""import os,pathlib,shutil,sys,tempfile
point = tempfile.mkstemp(dir={str(self.root)!r})[1]
shutil.copyfile(os.environ['FIXTURE_DB'], point)
print(point, flush=True)
sys.stdin.read()
""")
        self.tool("pg_dump", """import pathlib,sys
p = pathlib.Path(sys.argv[sys.argv.index('--file') + 1])
if '--schema-only' not in sys.argv:
    point = next(a for a in sys.argv if a.startswith('--snapshot=')).split('=', 1)[1]
    p.write_bytes(b'PGDMP' + pathlib.Path(point).read_bytes())
""")
        self.tool("pg_restore", "import pathlib,sys\nassert pathlib.Path(sys.argv[-1]).read_bytes().startswith(b'PGDMP')\nprint('fixture archive list')\n")
        events = self.root / "events"
        hook = self.tool("writer-hook", "import pathlib,sys\np=pathlib.Path(sys.argv[1]);p.write_text((p.read_text() if p.exists() else '')+sys.argv[2]+'\\n')\n")
        return {"runtime": str(runtime), "hub_database":"effective-fixture-database", "executables":{"personad":str(binary)}, "candidate":{"commit":"a"*40}, "config":{"backup":{
            "quiesce":[hook,str(events),"pause"], "resume":[hook,str(events),"resume"]}}}

    def pack(self, scope, excluded, output, progress):
        staged = webdev.StagedHistory(Path(tempfile.mkdtemp(dir=self.root)) / "files")
        webdev.archive_history(staged.freeze(scope, excluded), staged, output, progress, threading.Event())

    def test_missing_program_is_named_without_its_path_or_arguments(self):
        with self.assertRaises(FileNotFoundError) as caught:
            webdev.run([str(self.root / "private-dir" / "persona-missing-tool"), "--secret=hidden"])
        detail = webdev.failure_detail(caught.exception)
        self.assertEqual(detail, "persona-missing-tool is not installed or not on the Hub's PATH")
        self.assertNotIn("private-dir", detail)
        self.assertNotIn("hidden", detail)
        self.assertEqual(webdev.backup_failure_reason(caught.exception), "missing")
        # A missing working directory is not a missing program.
        self.tool("persona-present-tool", "")
        with self.assertRaises(FileNotFoundError) as caught:
            webdev.run(["persona-present-tool"], cwd=self.root / "absent")
        self.assertNotIsInstance(caught.exception, webdev.MissingProgram)

    def test_history_progress_counts_regular_files_and_skips_excluded_trees(self):
        root = self.root / "history"
        root.mkdir()
        (root / "keep").write_bytes(b"a" * (2 * 1024 * 1024))
        os.link(root / "keep", root / "same")
        (root / "empty").touch()
        (root / "link").symlink_to("keep")
        (root / "skip").mkdir()
        (root / "skip/excluded").write_bytes(b"discard")
        os.mkfifo(root / "fifo")
        elapsed = iter(range(100))
        events = []
        with patch.object(webdev.time, "monotonic", side_effect=lambda: next(elapsed)):
            progress = webdev.Progress("backing_up", events.append)
            progress.step("archive_files")
            archive = self.root / "files.tar.gz"
            with gzip.open(archive, "wb") as output:
                self.pack(webdev.HistoryScope((root,)), {root / "skip"}, output, progress)
        first = next(event for event in events if "bytes_total" in event)
        self.assertEqual((first["bytes_done"], first["bytes_total"], first["item_total"]), (0, 2 * 1024 * 1024, 2))
        self.assertTrue(any(0 < event.get("percent", 0) < 100 and event["bytes_per_second"] > 0 for event in events))
        self.assertEqual((events[-1]["item_done"], events[-1]["percent"]), (2, 100))
        self.assertNotIn(str(root), json.dumps(events))
        with tarfile.open(archive) as stream:
            self.assertEqual(stream.getnames(), ["root-0", "root-0/empty", "root-0/keep", "root-0/same", "root-0/link"])

    def test_progress_throttles_counters_and_resets_metrics_on_step_change(self):
        elapsed = 0
        events = []
        with patch.object(webdev.time, "monotonic", side_effect=lambda: elapsed):
            progress = webdev.Progress("backing_up", events.append)
            progress.step("database_dump", item_done=0, item_total=2, bytes_done=0)
            elapsed = 0.5
            progress.add_bytes(200)
            self.assertEqual(len(events), 1)
            elapsed = 0.75
            progress.add_bytes(100)
            self.assertEqual(events[-1]["bytes_per_second"], 400)
            self.assertEqual(events[-1]["percent"], 0)
            self.assertNotIn("bytes_total", events[-1])
            elapsed = 1.5
            progress.emit()
            self.assertEqual(events[-1]["bytes_per_second"], 260)
            progress.step("archive_files")
        self.assertEqual(events[-1]["elapsed_seconds"], 1)
        self.assertNotIn("bytes_done", events[-1])
        self.assertNotIn("item_total", events[-1])

    def test_database_dump_progress_uses_previous_snapshot_and_caps_at_99(self):
        request = self.history_fixture()
        request["config"]["backup"]["extra_databases"] = ["fixture-extra"]
        store = Path(request["runtime"]) / "update/development-backups"
        old_size = 1000
        new_size = 3000

        def old_dump(target, env, point, progress, before, compression, check_archive):
            target.write_bytes(b"x" * old_size)
            return old_size

        with patch.object(webdev, "dump_database", side_effect=old_dump):
            first = webdev.snapshot(request)

        # Newer damaged, incomplete and database-count-mismatched directories
        # must not become the byte estimate.
        broken = store / "snapshot-999999999999999-ffffffffffff"
        broken.mkdir()
        (broken / "manifest.json").write_text("{broken")

        def copy_manifest(source, name):
            destination = store / name
            shutil.copytree(source, destination)
            manifest = json.loads((destination / "manifest.json").read_text())
            manifest["id"] = name
            (destination / "manifest.json").write_text(json.dumps(manifest))
            return destination, manifest

        incomplete, _ = copy_manifest(store / first["id"], "snapshot-999999999999998-ffffffffffff")
        (incomplete / "database-1.dump").unlink()

        mismatched, manifest = copy_manifest(store / first["id"], "snapshot-999999999999997-ffffffffffff")
        manifest["databases"] = 1
        del manifest["files"]["database-1.dump"]
        (mismatched / "manifest.json").write_text(json.dumps(manifest))
        (mismatched / "database-1.dump").unlink()

        events = []

        def growing_dump(target, env, point, progress, before, compression, check_archive):
            progress.update(force=True, bytes_done=before + old_size // 2)
            progress.update(force=True, bytes_done=before + new_size)
            target.write_bytes(b"x" * new_size)
            return new_size

        with patch.object(webdev, "dump_database", side_effect=growing_dump):
            webdev.snapshot(request, webdev.Progress("backing_up", events.append))

        dump_events = [event for event in events if event["step"] == "database_dump"]
        self.assertTrue(dump_events)
        self.assertEqual(dump_events[0]["bytes_total"], 2 * old_size)
        self.assertEqual(dump_events[0]["percent"], 0)
        self.assertTrue(any(event.get("percent") == 25 for event in dump_events))
        self.assertTrue(any(event.get("percent") == 99 and event["item_done"] < event["item_total"]
                              for event in dump_events))
        final = dump_events[-1]
        self.assertEqual((final["item_done"], final["item_total"]), (2, 2))
        self.assertEqual(final["bytes_done"], 2 * new_size)
        self.assertEqual(final["bytes_total"], 2 * new_size)
        self.assertEqual(final["percent"], 100)

    def test_database_dump_progress_without_history_uses_item_count(self):
        request = self.history_fixture()
        request["config"]["backup"]["extra_databases"] = ["fixture-extra"]
        events = []
        sizes = iter((100, 200))

        def dump(target, env, point, progress, before, compression, check_archive):
            size = next(sizes)
            progress.update(force=True, bytes_done=before + size)
            target.write_bytes(b"x" * size)
            return size

        with patch.object(webdev, "dump_database", side_effect=dump):
            webdev.snapshot(request, webdev.Progress("backing_up", events.append))

        dump_events = [event for event in events if event["step"] == "database_dump"]
        self.assertTrue(dump_events)
        self.assertNotIn("bytes_total", dump_events[0])
        self.assertEqual(dump_events[0]["percent"], 0)
        self.assertTrue(any(event["item_done"] == 1 and event["percent"] == 50 and
                            "bytes_total" not in event for event in dump_events))
        final = dump_events[-1]
        self.assertEqual((final["item_done"], final["item_total"]), (2, 2))
        self.assertEqual(final["bytes_done"], 300)
        self.assertEqual(final["bytes_total"], 300)
        self.assertEqual(final["percent"], 100)

    def wait_file(self, path, process, timeout=30):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if path.exists():
                return
            if process.poll() is not None:
                self.fail("helper exited before " + path.name)
            time.sleep(.01)
        self.fail("timed out waiting for " + path.name)

    def wait_pid_file(self, path, process, timeout=30):
        """Wait until a helper has actually written its pid.

        The synthetic blocker creates the file and only then writes the pid; under a loaded runner the file can be
        observed between creation and the write, so a bare exists() wait followed by read_text() can see an empty
        file (CI failure: int('')).
        """
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            try:
                pid = int(path.read_text().strip())
                if pid > 0:
                    return pid
            except (FileNotFoundError, ValueError):
                pass
            if process.poll() is not None:
                self.fail("helper exited before " + path.name)
            time.sleep(.01)
        self.fail("timed out waiting for a pid in " + path.name)

    def test_cancellation_is_not_swallowed_while_waiting_for_a_child(self):
        # interrupt() unwinds by raising from the signal handler and ignores any
        # later signal, so code that catches OSError must not see the exception:
        # selectors drop an InterruptedError while run() reads a child's output
        # on every Python, and so does Python 3.15's kqueue wait on macOS (#30000).
        handlers = {s: signal.getsignal(s) for s in (signal.SIGINT, signal.SIGTERM)}
        self.addCleanup(lambda: [signal.signal(s, h) for s, h in handlers.items()])
        main = threading.main_thread().ident
        for output in (True, False):
            with self.subTest(output=output):
                ready = self.root / f"ready-{output}"
                child = self.tool(f"linger-{output}", f'''import os, pathlib, signal, time
signal.signal(signal.SIGINT, lambda *_: os._exit(0))
pathlib.Path({str(ready)!r} + ".tmp").write_text(str(os.getpid()))
os.replace({str(ready)!r} + ".tmp", {str(ready)!r})
time.sleep(30)
''')
                cancel_sent = []

                def cancel():
                    deadline = time.monotonic() + 15
                    while not ready.exists() and time.monotonic() < deadline:
                        time.sleep(.01)
                    time.sleep(.2)  # Past Popen's deferred cancellation and into the wait.
                    cancel_sent.append(time.monotonic())
                    signal.pthread_kill(main, signal.SIGINT)

                for s in handlers:
                    signal.signal(s, webdev.interrupt)
                sender = threading.Thread(target=cancel)
                sender.start()
                try:
                    with self.assertRaises(Exception) as caught:
                        webdev.run([child], output=output)
                    finished = time.monotonic()
                finally:
                    sender.join()
                self.assertTrue(ready.exists(), "child did not reach ready state before cancellation")
                self.assertTrue(cancel_sent, "cancellation signal was not sent")
                self.assertLess(finished - cancel_sent[0], 10, "cancellation waited for the child to exit")
                self.assertNotIsInstance(caught.exception, OSError, "code that catches OSError would swallow it")
                self.assertEqual(webdev.backup_failure_reason(caught.exception), "interrupted")
                with self.assertRaises(ProcessLookupError):
                    os.killpg(int(ready.read_text()), 0)

    def test_cancellation_resumes_writers_and_reaps_child_group(self):
        for phase, cancel_signal in (("quiesce", signal.SIGINT), ("dump", signal.SIGTERM),
                                     ("resume", signal.SIGINT), ("failed-resume", signal.SIGINT),
                                     ("stubborn-dump", signal.SIGINT)):
            with self.subTest(phase=phase), tempfile.TemporaryDirectory(dir=self.root) as directory:
                # Each cancellation gets an independent synthetic installation.
                previous_root = self.root
                self.root = Path(directory)
                child_group = None
                try:
                    request = self.history_fixture()
                    paused, entered, resumed, interrupted = [self.root / n for n in ("paused", "entered", "resumed", "interrupted")]
                    blocker = self.tool("blocker", f'''import os, pathlib, signal, sys, time
def interrupt(*_):
    pathlib.Path({str(interrupted)!r}).write_text('SIGINT')
    raise SystemExit(9)
signal.signal(signal.SIGINT, interrupt)
if {phase == 'stubborn-dump'!r}:
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
pathlib.Path({str(entered)!r} + '.tmp').write_text(str(os.getpid()))
os.replace({str(entered)!r} + '.tmp', {str(entered)!r})
while True: time.sleep(.01)
''')
                    pause = self.tool("pause", f"import pathlib\npathlib.Path({str(paused)!r}).touch()\n")
                    resume = self.tool("resume", f'''import pathlib, time
if {phase == 'resume'!r}: pathlib.Path({str(entered)!r}).touch()
time.sleep(.4)
if {phase == 'failed-resume'!r}: raise SystemExit(7)
pathlib.Path({str(paused)!r}).unlink(missing_ok=True)
pathlib.Path({str(resumed)!r}).touch()
''')
                    request["config"]["backup"].update(quiesce=[pause], resume=[resume])
                    if phase == "quiesce":
                        request["config"]["backup"]["quiesce"] = [self.tool("pause-block", f"import pathlib,os\npathlib.Path({str(paused)!r}).touch()\nos.execv({blocker!r},[{blocker!r}])\n")]
                    elif phase == "failed-resume":
                        self.tool("psql", Path(blocker).read_text().split("\n", 1)[1])  # Blocks inside the pause.
                    elif phase != "resume":
                        self.tool("pg_dump", "import sys\nif '--schema-only' in sys.argv: sys.exit(0)\n" +
                                  Path(blocker).read_text().split("\n", 1)[1])
                    request.update(operation="backup", result=str(self.root/"result.json"))
                    with subprocess.Popen([sys.executable, "-BS", str(ROOT/"server/internal/update/webdev.py")],
                                          stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                          text=True, start_new_session=True) as process:
                        try:
                            process.stdin.write(json.dumps(request))
                            process.stdin.close()
                            if phase == "resume":
                                # The resume hook only touches the file as a signal; it never writes a pid.
                                self.wait_file(entered, process)
                            else:
                                child_group = self.wait_pid_file(entered, process)
                            if phase != "resume":
                                process.send_signal(cancel_signal)
                            if phase == "resume":
                                time.sleep(.05)
                                process.send_signal(signal.SIGTERM)
                            exit_timeout = 30
                            if phase == "stubborn-dump":
                                # webdev.run allows 2s each for SIGINT, SIGTERM and SIGKILL, and runs
                                # capture() at nice(+10); reserve extra headroom under heavy CI load.
                                exit_timeout += 15
                            self.assertNotEqual(process.wait(timeout=exit_timeout), 0)
                        finally:
                            if process.poll() is None:
                                if child_group is not None:
                                    with contextlib.suppress(ProcessLookupError):
                                        os.killpg(child_group, signal.SIGKILL)
                                with contextlib.suppress(ProcessLookupError):
                                    os.killpg(process.pid, signal.SIGKILL)
                                with contextlib.suppress(ProcessLookupError):
                                    process.kill()
                                with contextlib.suppress(subprocess.TimeoutExpired):
                                    process.wait(timeout=15)
                    store = Path(request["runtime"])/"update/development-backups"
                    self.assertFalse((self.root/"result.json").exists())
                    self.assertFalse(any(store.glob(".incomplete-*")))
                    if phase == "failed-resume":
                        self.assertTrue(paused.exists())
                        self.assertTrue((store/"coordination-pending.json").exists())
                    else:
                        self.assertTrue(resumed.exists(), "cancellation interrupted resume")
                        self.assertFalse(paused.exists())
                        self.assertFalse((store/"coordination-pending.json").exists())
                    if phase != "resume":
                        if phase not in ("stubborn-dump", "failed-resume"):
                            self.assertTrue(interrupted.exists(), "child did not get graceful SIGINT")
                        with self.assertRaises(ProcessLookupError):
                            os.killpg(int(entered.read_text()), 0)
                    if phase == "failed-resume":
                        with self.assertRaisesRegex(ValueError, "coordination"):
                            webdev.preflight(request)
                    else:
                        webdev.preflight(request)
                finally:
                    if child_group is not None:
                        try:
                            os.killpg(child_group, signal.SIGKILL)
                        except ProcessLookupError:
                            pass
                    self.root = previous_root

    def test_retention_reads_only_inventory_and_keeps_unowned_or_changed_snapshots(self):
        request = self.history_fixture()
        store = Path(request["runtime"]) / "update/development-backups"
        protected = [store / webdev.snapshot(request)["id"]]
        valid = store / webdev.snapshot(request)["id"]
        request["config"]["backup"]["retain"] = 1

        def copy():
            path = store / f"snapshot-{len(protected):020d}-aaaaaaaaaaaa"
            shutil.copytree(valid, path)
            manifest = json.loads((path / "manifest.json").read_text())
            manifest["id"] = path.name
            (path / "manifest.json").write_text(json.dumps(manifest))
            protected.append(path)
            return path

        (copy() / "user-file").touch()
        ambiguous = copy()
        manifest = json.loads((ambiguous / "manifest.json").read_text())
        manifest["files"]["files.tar.zst"] = manifest["files"]["files.tar.gz"]
        (ambiguous / "manifest.json").write_text(json.dumps(manifest))
        with self.assertRaises(ValueError):
            webdev.read_manifest(ambiguous)
        (copy() / "database-0.dump").unlink()
        (copy() / "manifest.json").write_text("{")
        (copy() / "files.tar.gz").write_bytes(b"")
        linked = copy() / "files.tar.gz"
        linked.unlink()
        linked.symlink_to(self.root / "database.json")
        foreign = copy() / "manifest.json"
        foreign.write_text(json.dumps(dict(json.loads(foreign.read_text()), owner="other")))
        changed = protected[0] / "files.tar.gz"
        # Exercise a same-length change after publication, not just missing files.
        changed.write_bytes(bytes(changed.stat().st_size))
        with patch.object(webdev, "verify", wraps=webdev.verify) as verify, \
                patch.object(webdev, "digest", wraps=webdev.digest) as digest, \
                patch.object(webdev, "history_members", wraps=webdev.history_members) as read_tar:
            receipt = webdev.snapshot(request)
        self.assertEqual(receipt["pruned"], [valid.name])
        self.assertEqual(receipt["retained"], 1)
        self.assertTrue(all(p.is_dir() for p in protected))
        self.assertTrue(linked.is_symlink())
        verify.assert_called_once()
        self.assertEqual(verify.call_args.args[0].name, receipt["id"])
        read_tar.assert_called_once()
        hashed = [c.args[0] for c in digest.call_args_list]
        self.assertEqual({p.parent.name for p in hashed}, {receipt["id"]})
        for name in ("files.tar.gz", "program-personad.gz"):
            self.assertEqual(sum(p.name == name for p in hashed), 1)
        with self.assertRaisesRegex(ValueError, "checksum"):
            webdev.verify(changed.parent)

    def test_parallel_capture_failure_model(self):
        # Each real child waits for its peer. Serial capture hits the deadline.
        # Writers resume before either starts. Both groups must be gone at exit.
        request = self.history_fixture()
        # The compressor reads one byte, leaving the tar writer blocked on a full pipe.
        (Path(request["runtime"]) / "data/block").write_bytes(bytes(2 * 1024 * 1024))
        store = Path(request["runtime"]) / "update/development-backups"
        for failure, code, step in (("pg_dump", 17, "database_dump"), ("zstd", 19, "archive_files"),
                                    ("interrupt", None, "database_dump")):
            with self.subTest(failed=failure):
                work = self.root / failure
                work.mkdir()
                for program, other in (("pg_dump", "zstd"), ("zstd", "pg_dump")):
                    self.tool(program, f"""import os,pathlib,signal,sys,time
root = pathlib.Path({str(work)!r})
if '--schema-only' in sys.argv:
    assert '--compress=zstd:1' in sys.argv
    sys.exit(0)
if {program == "zstd"!r}:
    assert '-1' in sys.argv and '-T6' in sys.argv
    if not sys.stdin.buffer.read(1): sys.exit(0)
else:
    assert '--compress=zstd:1' in sys.argv
(root / {program!r}).write_text(str(os.getpid()))
deadline = time.monotonic() + 20
while time.monotonic() < deadline:
    if (root / {other!r}).exists():
        if {program == failure!r}: sys.exit({code})
        if {program == 'zstd' and failure == 'interrupt'!r}:
            os.kill(os.getppid(), signal.SIGTERM)
            signal.pause()
    time.sleep(.01)
sys.exit(42)
""")
                request["config"]["backup"]["resume"] = [self.tool("resume", f"""import pathlib
root = pathlib.Path({str(work)!r})
if any((root / name).exists() for name in ('pg_dump', 'zstd')): raise SystemExit(41)
(root / 'resumed').touch()
""")]
                with (work / "events").open("w+") as events:
                    request.update(operation="backup", result=str(work / "result"), progress_fd=events.fileno())
                    result = subprocess.run([sys.executable, "-BS", webdev.__file__], input=json.dumps(request),
                                            text=True, capture_output=True, pass_fds=(events.fileno(),), timeout=45)
                    self.assertNotEqual(result.returncode, 0)
                    events.seek(0)
                    self.assertEqual(json.loads(events.readlines()[-1])["step"], step)
                expected = {"reason": "command", "exit_code": code} if code else {"reason": "interrupted"}
                self.assertEqual(json.loads((work / "failure.json").read_text()), expected)
                self.assertTrue((work / "resumed").exists())
                for name in ("pg_dump", "zstd"):
                    with self.assertRaises(ProcessLookupError):
                        os.killpg(int((work / name).read_text()), 0)
                self.assertEqual([p.name for p in store.iterdir()], [".lock"])

    def test_unsupported_compression_uses_gzip_once(self):
        request = self.history_fixture()
        calls = self.root / "dump-args"
        self.tool("pg_dump", f"""import pathlib,sys
with open({str(calls)!r}, 'a') as log: print(' '.join(sys.argv[1:]), file=log)
if '--compress=zstd:1' in sys.argv: sys.exit(1)
pathlib.Path(sys.argv[-1]).write_bytes(b'PGDMP fixture')
""")
        receipt = webdev.snapshot(request)
        probe, real = calls.read_text().splitlines()
        self.assertIn("--schema-only", probe)
        self.assertIn("--compress=1", real)
        path = Path(request["runtime"]) / "update/development-backups" / receipt["id"]
        self.assertIn("files.tar.gz", webdev.verify(path)["files"])

    @unittest.skipUnless(shutil.which("zstd"), "needs the zstd CLI")
    def test_zstd_history_browse_extract_and_frame_integrity(self):
        request = self.history_fixture()
        (self.bin / "zstd").unlink()
        runtime = Path(request["runtime"])
        payload = os.urandom(2 * 1024 * 1024 + 3)
        (runtime / "data/block").write_bytes(payload)
        (runtime / "data/link").symlink_to("block")
        events = []
        receipt = webdev.snapshot(request, webdev.Progress("backing_up", events.append))
        path = runtime / "update/development-backups" / receipt["id"]
        artifact = path / "files.tar.zst"
        self.assertEqual(artifact.read_bytes()[:4], bytes.fromhex("28b52ffd"))
        steps = [e["step_index"] for e in events]
        self.assertEqual(steps, sorted(steps))
        self.assertEqual([e for e in events if e["step"] == "archive_files"][-1]["percent"], 100)
        tree = webdev.backup_entries(dict(request, backup_id=path.name, path="data"))
        self.assertIn("block", [entry["name"] for entry in tree["entries"]])
        dest = self.root / "restored"
        webdev.extract_history(path, dest)
        self.assertEqual((dest / "root-0/data/link").read_bytes(), payload)
        self.assertEqual((dest / "root-0/data/history.txt").read_text(), "synthetic history")
        manifest = webdev.read_manifest(path)
        artifact.write_bytes(artifact.read_bytes()[:-1])
        manifest["files"][artifact.name] = webdev.digest(artifact)
        (path / "manifest.json").write_text(json.dumps(manifest))
        with self.assertRaisesRegex(ValueError, "invalid history archive"):
            webdev.verify(path)

    def test_three_verified_snapshots_and_failure_retention(self):
        request = self.history_fixture()
        store = Path(request["runtime"]) / "update/development-backups"
        receipts = []
        for _ in range(5):
            receipts.append(webdev.snapshot(request))
        snapshots = sorted(p for p in store.iterdir() if webdev.NAME.fullmatch(p.name))
        self.assertEqual(len(snapshots), 3)
        self.assertEqual([p.name for p in snapshots], [r["id"] for r in receipts[-3:]])
        self.assertEqual(receipts[-1]["retained"], 3)
        manifest = webdev.verify(snapshots[-1])
        self.assertEqual(manifest["databases"], 1)
        self.assertEqual(json.loads((snapshots[-1]/"effective-databases.json").read_text()),["effective-fixture-database"])
        program = manifest["programs"]["personad"]
        unpacked = self.assert_fast_gzip(snapshots[-1] / program["file"], manifest["files"][program["file"]])
        self.assertEqual(unpacked, Path(request["executables"]["personad"]).read_bytes())
        self.assertEqual(hashlib.sha256(unpacked).hexdigest(), program["sha256"])
        history = self.assert_fast_gzip(snapshots[-1] / "files.tar.gz", manifest["files"]["files.tar.gz"])
        with tarfile.open(fileobj=io.BytesIO(history), mode="r:") as archive:
            self.assertEqual(archive.extractfile("root-0/data/history.txt").read(), b"synthetic history")
            self.assertEqual(archive.extractfile("root-0/secret.key").read(), b"fixture-key")
            self.assertEqual(archive.extractfile("root-0/web/index.html").read(), b"saved web override")
            self.assertFalse(any("update/development-backups" in m.name for m in archive))
        unrelated = store / "manual-backup"
        unrelated.mkdir()
        (unrelated/"keep").write_text("untouched")
        self.tool("pg_dump", "raise SystemExit(7)\n")
        with self.assertRaises(subprocess.CalledProcessError):
            webdev.snapshot(request)
        self.assertEqual(sorted(p.name for p in snapshots), sorted(p.name for p in store.iterdir() if webdev.NAME.fullmatch(p.name)))
        self.assertTrue((unrelated/"keep").exists())
        self.assertTrue((self.root/"events").read_text().endswith("pause\nresume\n"))
        self.assertFalse((store/"coordination-pending.json").exists())

    def test_slim_history_restores_live_state_and_respects_explicit_roots(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        previous = runtime / "web.prev"
        active = previous / "active"
        active.mkdir(parents=True)
        (active / "index.html").write_text("active web override")
        (previous / "stale.html").write_text("stale")
        kept = ["managers/assistant/manager.json", "managers/assistant/secret.key", "profiles/default/model",
                "personas/custom/look", "assistant/AGENTS.md", "assistant-settings.json", "mcp.json",
                "assistant-m-a1b2c3/AGENTS.md", "assistant-hooks/hooks/hooks.json",
                "tracks/a/SPACE.md", "tracks-m-a1b2c3/b/inbox/note.md",
                "extensions/installed/fixture/manifest.json", "extensions/data/fixture/state",
                "skills/custom/SKILL.md", "plugin-skills/shared/SKILL.md", "uploads/image", "data/web.prev/note",
                "data/notes/meeting.log", "tls/hub.crt", "docker/db-password", "hub.machines_kept/entry.json",
                "secret.key.prev", "secret.key.next-fixture", "apns.json", "apns_key.p8", "tailcat-hub.json",
                "handles.key", "devices.json", "phone_tools.json", "mail_accounts.json"]
        for name in kept:
            path = runtime / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("{}" if name.endswith(".json") else name)
        (runtime / "plugins").symlink_to("extensions")
        kept.append("plugins/installed/fixture/manifest.json")
        backup = request["config"]["backup"]
        original_quiesce = backup["quiesce"]
        for layout in ("default", "extra-root", "knowledge", "active-web"):
            with self.subTest(layout=layout):
                manager = runtime / kept[0]
                backup["quiesce"] = original_quiesce
                backup.pop("extra_roots", None)
                manager.write_text("{}")
                if layout == "extra-root":
                    backup["extra_roots"] = [str(previous)]
                elif layout == "knowledge":
                    kb = previous / "notes"
                    kb.mkdir()
                    # Capture the final write made while the external pause drains.
                    backup["quiesce"] = [sys.executable, "-c",
                        "import pathlib,sys; pathlib.Path(sys.argv[1]).write_text(sys.argv[2])",
                        str(manager), json.dumps({"kb_dir": str(kb)})]
                elif layout == "active-web":
                    (runtime / "web").rename(runtime / "unused-web")
                    (previous / "current").symlink_to(active.name)
                    (runtime / "web").symlink_to(previous / "current")
                receipt = webdev.snapshot(request)
                snapshot = runtime / "update/development-backups" / receipt["id"]
                destination = self.root / layout
                webdev.extract_history(snapshot, destination)
                restored = destination / "root-0"
                self.assertEqual((restored / "web.prev").exists(), layout != "default")
                self.assertEqual((restored / "web.prev/stale.html").exists(), layout == "extra-root")
                if layout == "active-web":
                    self.assertEqual(os.readlink(restored / "web"), "web.prev/active")
                for name in [*kept, "hub.json", "data/history.txt", "secret.key", "web/index.html"]:
                    self.assertEqual((restored / name).read_bytes(), (runtime / name).read_bytes())
                self.assertEqual((snapshot / "database-0.dump").read_bytes()[5:], (self.root / "database.json").read_bytes())

    def test_absolute_symlink_containment_through_symlinked_parent(self):
        # macOS resolves the default TMPDIR through /var -> /private/var; a Linux CI
        # TMPDIR usually has no such link, so build the same parent-link layout explicitly.
        request = self.history_fixture()
        real_area = self.root / "real-area"
        real_area.mkdir()
        (self.root / "runtime").rename(real_area / "runtime")
        link_area = self.root / "link-area"
        link_area.symlink_to(real_area)
        runtime = link_area / "runtime"
        request["runtime"] = str(runtime)

        previous = runtime / "web.prev"
        active = previous / "active"
        active.mkdir(parents=True)
        (active / "index.html").write_text("active web override")
        (previous / "current").symlink_to(active.name)
        (runtime / "web").rename(runtime / "unused-web")
        (runtime / "web").symlink_to(previous / "current")

        receipt = webdev.snapshot(request)
        snapshot = runtime / "update" / "development-backups" / receipt["id"]
        destination = self.root / "symlinked-parent"
        webdev.extract_history(snapshot, destination)
        restored_web = destination / "root-0" / "web"
        self.assertEqual(os.readlink(restored_web), "web.prev/active")
        self.assertEqual((restored_web / "index.html").read_text(), "active web override")

        # An absolute link whose resolved target leaves the resolved history root is still
        # rejected, even when its text spells the symlinked parent prefix. The link must
        # live under a declared subtree (runtime/data) to be traversed by history_entries.
        outside = self.root / "outside-target"
        outside.mkdir()
        (outside / "secret").write_text("outside")
        evil_link = runtime / "data" / "evil-link"
        evil_link.parent.mkdir(parents=True, exist_ok=True)
        evil_link.symlink_to(outside)
        with self.assertRaises(webdev.BackupValidationError) as caught:
            webdev.snapshot(request)
        self.assertIn("outside its history root", str(caught.exception))

        # A cancelled ".." spelling is rejected on canonical-spelling grounds even though
        # resolving it would land inside the root.
        dotdot_link = runtime / "data" / "dotdot-link"
        dotdot_link.symlink_to(str(runtime) + "/data/../data/history.txt")
        with self.assertRaises(webdev.BackupValidationError) as caught_dotdot:
            webdev.snapshot(request)
        self.assertIn("non-canonical", str(caught_dotdot.exception))

    def test_runtime_allowlist_prunes_excluded_and_undeclared_subtrees(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        excluded = (
            "task-workspaces/task/git/repo.git/objects/pack/tmp_pack_fixture", "repos/mirror/data",
            "task-workspaces/stores/repo.git/objects/pack/pack-fixture.pack",
            "runtime-packages/bridge/assets", "cache/thumb", "logs/old", "run/pid", "hub.log.1",
            "finished-terminal-tails/example.txt",
            "node-attach.sock", "runtime.pipe", "runtime.pipe.tmp-fixture", ".heavy-disk-pressure.json",
            ".heavy-disk-pressure.json.tmp-fixture", "shell.lock", "resident.run", "backups/old.tar", "releases/dist",
            "update/development/repo-cache.git/objects/pack/fixture.pack", "update/development/repo-cache.lock",
            "future-feature/large-file", "unknown.json", "docker/unrelated/state",
            "controlled-upgrade/attempt.json", "managers/assistant/controlled-upgrade/attempt.json",
            "assistant-m-added-feature/unrelated", "tracks-m-abcdex/unrelated",
            "assistant/tmp/clone/.git/objects/pack/tmp_pack_fixture",
            "assistant-m-a1b2c3/tmp/clone/file",
            "extensions/cache/packages/cached", "extensions/run/worker/state",
            "extensions/demo/checkpoints/stage1-snapshot.json.gz",
            "managers/assistant/plugins/demo/checkpoints/stage1-snapshot.json.gz",
            "extensions/machine-tools/openxhs/ffmpeg/bin/meta",
            "plugins/machine-tools/openxhs/ffmpeg/bin/meta",
            "managers/assistant/extensions/machine-tools/openxhs/ffmpeg/bin/meta",
            "managers/assistant/plugins/machine-tools/openxhs/ffmpeg/bin/meta",
            "data/.search/index",
            "managers/assistant/cache/remote-images/image", "managers/assistant/manager.log",
            "managers/assistant/.manager-update.lock", "data/.lock", "data/.heavy-disk.lock",
            "managers/m-0a1b2c/node-attach.sock.run", "managers/m-0a1b2c/node.sock", "managers/m-0a1b2c/runtime.sock",
            "managers/m-0a1b2c/run/perm-occurrences.json", "managers/m-0a1b2c/bin/node/personad",
            "managers/m-0a1b2c/node-spool.jsonl", "managers/m-0a1b2c/node-spool.jsonl.sending",
            "managers/m-0a1b2c/owner-lines.json", "managers/m-0a1b2c/report-outbox/report.json",
            "managers/m-0a1b2c/start-requests/request.json", "managers/m-0a1b2c/finished-terminal-tails/tail.txt",
            "managers/assistant/update/development-manager/retry.json",
            "uploads/terminal/expired", "uploads/snapshots/earlier-backup", "net-expose.json",
            "kiro-runtime/identities/native.json", "cursor-usage.off",
        )
        for name in excluded:
            path = runtime / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("out of scope")
        (runtime / "extensions/demo/checkpoints/state.json").write_text("rollback")
        (runtime / "managers/assistant/plugins/demo/checkpoints/stage1-snapshot.json.gz.old").touch()
        (runtime / "uploads/image").write_text("stored upload")
        # Only the tmp subtrees leave the two Assistant workspaces; their state stays archived.
        (runtime / "assistant/workspace-state.json").write_text("assistant state")
        (runtime / "assistant-m-a1b2c3/workspace-state.json").write_text("manager state")
        # External host-tool symlinks inside extensions/machine-tools/ (and legacy/manager variants)
        # must be pruned without failing archive symlink containment validation, while downloaded
        # tools under extensions/tools/ (including names starting with "machine-") remain archived.
        host_tool = self.root / "host-ffmpeg"
        host_tool.write_text("#!/bin/sh\necho ffmpeg\n")
        for rel_link in (
            "extensions/machine-tools/openxhs/ffmpeg/bin/ffmpeg",
            "plugins/machine-tools/openxhs/ffmpeg/bin/ffmpeg",
            "managers/assistant/extensions/machine-tools/openxhs/ffmpeg/bin/ffmpeg",
            "managers/assistant/plugins/machine-tools/openxhs/ffmpeg/bin/ffmpeg",
        ):
            link_path = runtime / rel_link
            link_path.parent.mkdir(parents=True, exist_ok=True)
            link_path.symlink_to(host_tool)
        downloaded_machine_tool = runtime / "extensions/tools/demo/machine-vision-0123456789ab/pkg/bin/machine-vision"
        downloaded_machine_tool.parent.mkdir(parents=True, exist_ok=True)
        downloaded_machine_tool.write_text("downloaded tool")
        store = runtime / "uploads/snapshots"
        store.chmod(0o700)
        request["config"]["backup"]["directory"] = str(store)

        # Fail if collection even enters unrelated subtrees. A broad extra root
        # that names the runtime still uses the runtime path registry.
        request["config"]["backup"]["extra_roots"] = [str(runtime), str(runtime / "extensions/cache")]
        list_children = Path.iterdir

        def checked_children(path):
            self.assertNotIn(path.name, {"task-workspaces", "future-feature", "repos", "runtime-packages"})
            return list_children(path)

        with patch.object(Path, "iterdir", checked_children):
            receipt = webdev.snapshot(request)
        snapshot = store / receipt["id"]
        manifest = webdev.verify(snapshot)
        self.assertEqual(manifest["backup_policy_version"], webdev.BACKUP_POLICY_VERSION)
        self.assertIn("web/", manifest["backup_scope"]["runtime_paths"])
        self.assertIn("task-workspaces/", manifest["backup_scope"]["runtime_exclusions"])
        self.assertIn("assistant/tmp/", manifest["backup_scope"]["runtime_exclusions"])
        self.assertIn(
            "assistant-m-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]/tmp/",
            manifest["backup_scope"]["runtime_exclusions"],
        )
        self.assertIn("finished-terminal-tails/", manifest["backup_scope"]["runtime_exclusions"])
        self.assertIn(".search/", manifest["backup_scope"]["knowledge_exclusions"])
        self.assertIn("outbound_compose.jsonl*", manifest["backup_scope"]["knowledge_exclusions"])
        self.assertIn("outbound_doc_writes.jsonl*", manifest["backup_scope"]["knowledge_exclusions"])
        self.assertIn(".heavy-disk.lock", manifest["backup_scope"]["knowledge_exclusions"])
        with tarfile.open(snapshot / "files.tar.gz") as archive:
            names = set(archive.getnames())
            self.assertEqual(archive.extractfile("root-0/extensions/demo/checkpoints/state.json").read(), b"rollback")
            self.assertIn("root-0/managers/assistant/plugins/demo/checkpoints/stage1-snapshot.json.gz.old", names)
            self.assertEqual(archive.extractfile("root-0/uploads/image").read(), b"stored upload")
            self.assertEqual(archive.extractfile("root-0/assistant/workspace-state.json").read(), b"assistant state")
            self.assertEqual(archive.extractfile("root-0/assistant-m-a1b2c3/workspace-state.json").read(), b"manager state")
            self.assertEqual(
                archive.extractfile("root-0/extensions/tools/demo/machine-vision-0123456789ab/pkg/bin/machine-vision").read(),
                b"downloaded tool",
            )
        for name in excluded:
            self.assertNotIn("root-0/" + name, names)
        for rel_link in (
            "extensions/machine-tools/openxhs/ffmpeg/bin/ffmpeg",
            "plugins/machine-tools/openxhs/ffmpeg/bin/ffmpeg",
            "managers/assistant/extensions/machine-tools/openxhs/ffmpeg/bin/ffmpeg",
            "managers/assistant/plugins/machine-tools/openxhs/ffmpeg/bin/ffmpeg",
        ):
            self.assertNotIn("root-0/" + rel_link, names)
        self.assertNotIn("root-0/uploads/snapshots", names)

    def test_backup_scope_browses_one_level_and_explains_effective_rules(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        files = ("extensions/installed/example.json", "extensions/cache/package",
                 "extensions/installed/checkpoints/stage1-snapshot.json.gz", "extensions/installed/checkpoints/state.json",
                 "extensions/machine-tools/openxhs/ffmpeg/bin/placeholder",
                 "task-workspaces/task/pack", "new-workspace/note", "docker/db-password",
                 "docker/unrelated/state", "data/.search/index", "uploads/terminal/paste",
                 "data/outbound_compose.jsonl", "data/outbound_compose.jsonl.1",
                 "data/outbound_doc_writes.jsonl", "data/outbound_doc_writes.jsonl.1",
                 "data/recordings/meeting/attachments/audio/segment", "tls/hub.key",
                 "assistant/workspace-state.json", "assistant/tmp/repo/HEAD",
                 "assistant-m-a1b2c3/workspace-state.json", "assistant-m-a1b2c3/tmp/repo/HEAD")
        for name in files:
            file = runtime / name
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_text("synthetic private contents")
        with (runtime / "task-workspaces/task/pack").open("r+b") as stream:
            stream.truncate(11 * 1024 ** 3)
        subtree = (runtime / "task-workspaces/task").stat()
        scandir = os.scandir

        def check_single_level(path):
            if isinstance(path, int):
                info = os.fstat(path)
                self.assertFalse(info.st_dev == subtree.st_dev and info.st_ino == subtree.st_ino,
                                 "root inspection entered an excluded workspace")
            return scandir(path)

        def browse(path=""):
            tree = webdev.backup_scope(dict(request, path=path))
            self.assertEqual(tree["path"], path)
            self.assertEqual(tree["policy_version"], webdev.BACKUP_POLICY_VERSION)
            for secret in ("synthetic private contents", "synthetic history", "fixture-key",
                           request["hub_database"], str(runtime)):
                self.assertNotIn(secret, json.dumps(tree))
            return tree, {e["name"]: e for e in tree["entries"]}

        with patch.object(webdev, "run", side_effect=AssertionError("inspection started a subprocess")), \
                patch.object(webdev, "history_entries", side_effect=AssertionError("inspection walked the archive scope")):
            with patch.object(webdev.os, "scandir", check_single_level):
                tree, root = browse()
            self.assertEqual(tree["parent"], "")
            self.assertEqual(tree["breadcrumbs"], [])
            self.assertEqual(root["hub.json"]["size"], (runtime / "hub.json").stat().st_size)
            self.assertEqual(root["hub.json"]["purpose_key"], "hub_config")
            self.assertTrue(root["Hub database"]["included"])
            self.assertTrue(any(e["kind"] == "program" for e in root.values()))
            for name in ("data", "extensions", "uploads", "docker", "assistant"):
                self.assertTrue(root[name]["included"])
                self.assertTrue(root[name]["has_nested_exclusions"])
                self.assertNotIn("size", root[name])
            self.assertFalse(root["task-workspaces"]["included"])
            self.assertEqual(root["task-workspaces"]["purpose_key"], "task_workspaces")
            self.assertEqual(root["new-workspace"]["purpose_key"], "undeclared")
            self.assertIn("excluded", root["new-workspace"]["purpose"])

            assistant = browse("assistant")[1]
            self.assertTrue(assistant["workspace-state.json"]["included"])
            self.assertFalse(assistant["tmp"]["included"])
            self.assertEqual(assistant["tmp"]["purpose_key"], "assistant_tmp")
            self.assertTrue(assistant["tmp"]["has_children"])
            manager_assistant = browse("assistant-m-a1b2c3")[1]
            self.assertTrue(manager_assistant["workspace-state.json"]["included"])
            self.assertFalse(manager_assistant["tmp"]["included"])
            self.assertEqual(manager_assistant["tmp"]["purpose_key"], "manager_assistant_tmp")

            _, extensions = browse("extensions")
            self.assertEqual(set(extensions), {"cache", "installed", "machine-tools"})
            self.assertFalse(extensions["cache"]["included"])
            self.assertEqual(extensions["cache"]["purpose_key"], "extension_cache")
            self.assertFalse(extensions["machine-tools"]["included"])
            self.assertEqual(extensions["machine-tools"]["purpose_key"], "extension_machine_tools")
            self.assertTrue(extensions["installed"]["included"])
            self.assertEqual(extensions["installed"]["purpose_key"], "extensions")
            _, checkpoints = browse("extensions/installed/checkpoints")
            self.assertFalse(checkpoints["stage1-snapshot.json.gz"]["included"])
            self.assertTrue(checkpoints["state.json"]["included"])
            data_entries = browse("data")[1]
            self.assertFalse(data_entries[".search"]["included"])
            self.assertFalse(data_entries["outbound_compose.jsonl"]["included"])
            self.assertEqual(data_entries["outbound_compose.jsonl"]["purpose_key"], "outbound_compose_telemetry")
            self.assertFalse(data_entries["outbound_compose.jsonl.1"]["included"])
            self.assertEqual(data_entries["outbound_compose.jsonl.1"]["purpose_key"], "outbound_compose_telemetry")
            self.assertFalse(data_entries["outbound_doc_writes.jsonl"]["included"])
            self.assertEqual(data_entries["outbound_doc_writes.jsonl"]["purpose_key"], "outbound_doc_write_ledger")
            self.assertFalse(data_entries["outbound_doc_writes.jsonl.1"]["included"])
            self.assertEqual(data_entries["outbound_doc_writes.jsonl.1"]["purpose_key"], "outbound_doc_write_ledger")
            tree, meeting = browse("data/recordings/meeting/attachments")
            self.assertEqual(tree["parent"], "data/recordings/meeting")
            self.assertEqual(tree["breadcrumbs"][-1], {"name": "attachments", "path": tree["path"]})
            self.assertEqual(meeting["audio"]["purpose_key"], "meeting_audio")
            self.assertFalse(browse("uploads")[1]["terminal"]["included"])
            self.assertTrue(browse("docker")[1]["db-password"]["included"])
            self.assertFalse(browse("docker")[1]["unrelated"]["included"])
            self.assertEqual(browse("task-workspaces/task")[1]["pack"]["purpose_key"], "task_workspaces")
            self.assertFalse(browse("new-workspace")[1]["note"]["included"])

    def test_backup_scope_uses_safe_external_roots_and_database_labels(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        external_kb = self.root / "private-knowledge-location"
        external_extra = self.root / "private-operator-location"
        for folder in (external_kb, external_extra, runtime / "@kb-1"):
            folder.mkdir()
            (folder / "note").write_text("synthetic private contents")
        (external_kb / ".search").mkdir()
        manager = runtime / "managers/local"
        manager.mkdir(parents=True)
        (manager / "manager.json").write_text(json.dumps({
            "database_url": "fixture-manager-connection", "kb_dir": str(external_kb),
        }))
        request["config"]["backup"].update(extra_roots=[str(external_extra)],
                                           extra_databases=["fixture-extra-connection", request["hub_database"]])
        root = webdev.backup_scope(request)
        entries = root["entries"]
        self.assertEqual(len({e["path"] for e in entries}), len(entries))
        for secret in (str(external_kb), str(external_extra), external_kb.name, external_extra.name,
                       "fixture-manager-connection", "fixture-extra-connection", request["hub_database"]):
            self.assertNotIn(secret, json.dumps(root))
        self.assertEqual({e["name"] for e in entries if e["kind"] == "database"},
                         {"Hub database", "Local Manager database", "Extra database"})
        roots = {e["purpose_key"]: e for e in entries if e["path"].startswith("@") and e["included"]}
        kb = roots["configured_knowledge_base"]
        kb_tree = webdev.backup_scope(dict(request, path=kb["path"]))
        self.assertEqual(kb_tree["breadcrumbs"], [{"name": kb["name"], "path": kb["path"]}])
        kb_entries = {e["name"]: e for e in kb_tree["entries"]}
        self.assertFalse(kb_entries[".search"]["included"])
        self.assertTrue(kb_entries["note"]["included"])
        extra = roots["extra_root"]
        self.assertTrue(webdev.backup_scope(dict(request, path=extra["path"]))["entries"][0]["included"])
        local = next(e for e in entries if e["name"] == "@kb-1")
        self.assertFalse(webdev.backup_scope(dict(request, path=local["path"]))["entries"][0]["included"])

    def test_backup_scope_rejects_unsafe_paths_and_reports_symlinks_as_leaves(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        outside = self.root / "outside"
        outside.mkdir()
        (outside / "private-name").touch()
        (runtime / "data/link").symlink_to(outside)
        tree = webdev.backup_scope(dict(request, path="data"))
        link = next(e for e in tree["entries"] if e["name"] == "link")
        self.assertEqual(link["kind"], "symlink")
        self.assertFalse(link["has_children"])
        self.assertNotIn(str(outside), json.dumps(tree))
        for path in ("../outside", "/data", "data/../web", "data/./sub", "data//sub",
                     "data/", "data\\sub", "data/\x00", "data/link", "data/link/sub",
                     "secret.key", "@unconfigured"):
            with self.subTest(path=path), self.assertRaises(ValueError):
                webdev.backup_scope(dict(request, path=path))

    def test_backup_scope_does_not_discover_roots_through_manager_links(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        outside = self.root / "outside"
        outside.mkdir()
        (outside / "manager.json").write_text(json.dumps({"kb_dir": str(outside)}))
        (runtime / "managers").mkdir()
        (runtime / "managers/alias").symlink_to(outside)
        tree = webdev.backup_scope(request)
        self.assertFalse(any(e["path"].startswith("@kb-") for e in tree["entries"]))
        (runtime / "managers/alias").unlink()
        (runtime / "managers/local").mkdir()
        (runtime / "managers/local/manager.json").symlink_to(outside / "manager.json")
        with self.assertRaises(ValueError):
            webdev.backup_scope(request)

    def test_backup_scope_keeps_registry_under_a_broad_extra_root(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        (runtime / "undeclared").mkdir()
        request["config"]["backup"].update(extra_roots=[str(self.root)])
        tree = webdev.backup_scope(request)
        local = next(e for e in tree["entries"] if e["name"] == "undeclared")
        self.assertFalse(local["included"])
        extra = next(e for e in tree["entries"] if e["purpose_key"] == "extra_root")
        alternate = webdev.backup_scope(dict(request, path=f'{extra["path"]}/{runtime.name}'))
        self.assertFalse(next(e["included"] for e in alternate["entries"] if e["name"] == "undeclared"))

    def test_explicit_roots_keep_only_requested_runtime_subtree(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        local_extra = runtime / "operator-data/selected"
        external = self.root / "extra"
        for root in (local_extra, external):
            root.mkdir(parents=True)
            (root / "state").write_text(root.name)
        (local_extra.parent / "unrelated").touch()
        request["config"]["backup"]["extra_roots"] = [str(local_extra), str(external)]
        receipt = webdev.snapshot(request)
        snapshot = runtime / "update/development-backups" / receipt["id"]
        manifest = webdev.verify(snapshot)
        runtime_prefix = f"root-{manifest['roots'].index(str(runtime.resolve()))}"
        external_prefix = f"root-{manifest['roots'].index(str(external.resolve()))}"
        with tarfile.open(snapshot / "files.tar.gz") as archive:
            self.assertEqual(archive.extractfile(f"{runtime_prefix}/operator-data/selected/state").read(), b"selected")
            self.assertNotIn(f"{runtime_prefix}/operator-data/unrelated", archive.getnames())
            self.assertEqual(archive.extractfile(f"{external_prefix}/state").read(), b"extra")

    def test_runtime_path_registry_has_complete_metadata(self):
        specs = webdev.RUNTIME_PATH_SPECS
        self.assertTrue(specs)
        keys = set()
        paths = set()
        for entry in specs:
            with self.subTest(path=entry.path):
                self.assertEqual(Path(entry.path).as_posix(), entry.path.rstrip("/"))
                self.assertFalse(Path(entry.path).is_absolute())
                self.assertNotIn("..", Path(entry.path).parts)
                self.assertIn(entry.category, {"programs", "databases", "config", "state", "excluded"})
                self.assertIn(entry.scope, {"runtime", "knowledge"})
                self.assertIs(type(entry.backup), bool)
                self.assertIs(type(entry.hub_version_coupled), bool)
                if entry.backup:
                    self.assertTrue(entry.hub_version_coupled)
                    self.assertEqual(entry.scope, "runtime")
                self.assertRegex(entry.purpose_key, r"^[a-z][a-z0-9_]+$")
                self.assertTrue(entry.purpose.strip())
                self.assertNotIn(entry.purpose_key, keys)
                self.assertNotIn(entry.path, paths)
                keys.add(entry.purpose_key)
                paths.add(entry.path)

    def test_runtime_layout_covers_registry_paths_and_choices(self):
        layout = (ROOT / "docs/operations/runtime-layout.md").read_text()
        rows = [line.split(" | ") for line in layout.splitlines() if line.startswith("| `")]
        documented = {row[0].removeprefix("| "): (row[2], row[3]) for row in rows}
        for entry in webdev.RUNTIME_PATH_SPECS:
            with self.subTest(path=entry.path):
                self.assertEqual(documented.get(f"`{entry.path}`"), (
                    "Yes" if entry.hub_version_coupled else "No", "Yes" if entry.backup else "No",
                ))

    def test_only_the_final_copy_and_the_pin_run_while_writers_are_paused(self):
        request = self.history_fixture()
        hooks = self.root / "events"
        steps, niced = [], {}
        def observe(event):
            step = event["step"]
            if steps and steps[-1] == step:
                return
            steps.append(step)
            niced[step] = self.nice.call_count
            expected = {"preflight": None, "archive_files": None, "quiesce": None, "resume_writers": ["pause"]}
            lines = hooks.read_text().splitlines() if hooks.exists() else None
            self.assertEqual(lines, expected.get(step, ["pause", "resume"]), step)
        webdev.snapshot(request, webdev.Progress("backing_up", observe))
        self.assertEqual(steps, ["preflight", "archive_files", "quiesce", "resume_writers", "database_dump",
                                 "archive_programs", "verify_snapshot"])
        # Copy workers may run at a lower priority, the pause never does.
        self.assertEqual(niced["quiesce"], niced["resume_writers"])
        self.assertEqual(niced["database_dump"], niced["resume_writers"] + 1)

    def test_pause_copies_exactly_what_changed(self):
        root = self.root / "history"
        root.mkdir()
        for name in ("same", "appended", "rewritten", "replaced", "deleted", "renamed"):
            (root / name).write_bytes(b"old content")
        os.link(root / "appended", root / "appended-link")
        os.utime(root / "rewritten", (1_700_000_000, 1_700_000_000))
        scope = webdev.HistoryScope((root,))
        progress = webdev.Progress("backing_up")
        progress.step("archive_files")
        staged = webdev.StagedHistory(self.root / "staged")
        # Nothing has settled yet, so the early pass must not trust any copy.
        staged.copy_ahead(scope, set(), 0, progress)
        self.assertEqual(staged.copies, {})
        with patch.object(webdev, "SETTLED_NS", 0):
            time.sleep(.05)
            staged.copy_ahead(scope, set(), 0, progress)
        self.assertEqual(len(staged.copies), 6)

        with (root / "appended").open("ab") as stream:
            stream.write(b" and more")
        # The size and modification time match again. Only the change time differs.
        (root / "rewritten").write_bytes(b"new content")
        os.utime(root / "rewritten", (1_700_000_000, 1_700_000_000))
        (root / "next").write_bytes(b"new content")
        os.replace(root / "next", root / "replaced")
        (root / "deleted").unlink()
        (root / "renamed").rename(root / "moved")
        (root / "added").write_bytes(b"added")
        before = staged.created
        history = staged.freeze(scope, set())
        self.assertEqual(staged.created - before, 5)  # appended, rewritten, replaced, moved, added

        # Writers are running again: none of this may reach the archive.
        for path in list(root.iterdir()):
            path.unlink()
        (root / "late").write_bytes(b"late")
        output = io.BytesIO()
        webdev.archive_history(history, staged, output, progress, threading.Event())
        output.seek(0)
        with tarfile.open(fileobj=output) as archive:
            saved = {m.name: archive.extractfile(m).read() for m in archive if not m.isdir()}
        self.assertEqual(saved, {"root-0/" + name: content for name, content in {
            "added": b"added", "appended": b"old content and more", "appended-link": b"old content and more",
            "moved": b"old content", "replaced": b"new content", "rewritten": b"new content", "same": b"old content"}.items()})
        # Each copy is gone once it is packed, so staging and archive share one allowance.
        self.assertFalse(any(copy.exists() for _, copy in staged.copies.values()))

    def test_random_changes_freeze_the_tree_at_the_pause(self):
        # Compare the archive with a plain read of the tree, over seeded edits in
        # every window: before, between and after the copies, and after the pause.
        def edit(rng, root):
            files = [p for p in root.rglob("*") if p.is_file() and not p.is_symlink()]
            path = rng.choice(files) if files else root / "first"
            kind = rng.choice(("append", "same-size", "replace", "delete", "rename", "add", "link"))
            if kind == "append" or not files:
                with path.open("ab") as stream:
                    stream.write(rng.randbytes(rng.randint(1, 50)))
            elif kind == "same-size":
                before = path.stat()
                path.write_bytes(rng.randbytes(before.st_size))
                os.utime(path, ns=(before.st_atime_ns, before.st_mtime_ns))
            elif kind == "delete":
                path.unlink()
            else:
                other = root / rng.choice(("a", "b")) / f"n{rng.randint(0, 9)}"
                other.parent.mkdir(exist_ok=True)
                if kind == "replace":
                    (root / "next").write_bytes(rng.randbytes(path.stat().st_size))
                    os.replace(root / "next", path)
                elif kind == "rename":
                    path.rename(other)
                elif kind == "add":
                    other.write_bytes(rng.randbytes(rng.randint(0, 50)))
                elif not other.exists():
                    os.link(path, other)

        for seed in range(60):
            with self.subTest(seed=seed), tempfile.TemporaryDirectory(dir=self.root) as folder:
                rng, root = random.Random(seed), Path(folder) / "tree"
                root.mkdir()
                for i in range(6):
                    (root / f"f{i}").write_bytes(rng.randbytes(20))
                edits = lambda most: [edit(rng, root) for _ in range(rng.randint(0, most))]
                staged, scope = webdev.StagedHistory(Path(folder) / "staged"), webdev.HistoryScope((root,))
                # A short settling time keeps the run fast and both outcomes common.
                with patch.object(webdev, "SETTLED_NS", 20_000_000):
                    for _ in range(2):
                        time.sleep(rng.choice((0, .03)))
                        staged.refresh(list(webdev.history_entries(scope, set(), live=True)), True)
                        edits(4)
                expected = {"root-0/" + p.relative_to(root).as_posix(): p.read_bytes() for p in root.rglob("*") if p.is_file()}
                history = staged.freeze(scope, set())
                self.assertEqual(len(staged.copies), len({p.stat().st_ino for p in root.rglob("*") if p.is_file()}))
                edits(8)
                if not expected:
                    continue
                output = io.BytesIO()
                progress = webdev.Progress("backing_up")
                progress.step("archive_files")
                webdev.archive_history(history, staged, output, progress, threading.Event())
                output.seek(0)
                with tarfile.open(fileobj=output) as archive:
                    self.assertEqual({m.name: archive.extractfile(m).read() for m in archive if not m.isdir()}, expected)

    def test_replaced_files_never_need_room_for_both_copies(self):
        root = self.root / "history"
        root.mkdir()
        (root / "large").write_bytes(bytes(3000))
        scope, staged = webdev.HistoryScope((root,)), webdev.StagedHistory(self.root / "staged")
        progress = webdev.Progress("backing_up")
        progress.step("archive_files")
        peak, copy = [], webdev.StagedHistory.copy
        def measured(*args):
            result = copy(*args)
            peak.append(sum(p.stat().st_size for p in staged.folder.rglob("*") if p.is_file()))
            return result
        with patch.object(webdev, "SETTLED_NS", 0), patch.object(webdev.StagedHistory, "copy", measured):
            time.sleep(.05)
            staged.copy_ahead(scope, set(), 0, progress)
            (root / "next").write_bytes(bytes(3000))
            os.replace(root / "next", root / "large")
            staged.freeze(scope, set())
        self.assertEqual(peak, [3000, 3000])
        # Growth during the first pass is refused by the second check, still before the pause.
        refresh, free = webdev.StagedHistory.refresh, shutil.disk_usage(self.root)._replace(free=4000)
        def growing(*args, **kwargs):
            result = refresh(*args, **kwargs)
            (root / "added").write_bytes(bytes(5000))
            return result
        again = webdev.StagedHistory(self.root / "again")
        with patch.object(webdev.shutil, "disk_usage", return_value=free), \
                patch.object(webdev.StagedHistory, "refresh", growing), self.assertRaises(webdev.BackupSpaceError):
            again.copy_ahead(scope, set(), 0, progress)

    def test_walk_and_copy_tolerate_files_that_vanish_while_writers_run(self):
        root = self.root / "history"
        (root / "folder").mkdir(parents=True)
        for name in ("folder/gone", "swapped", "kept"):
            (root / name).write_bytes(b"content")
        scope = webdev.HistoryScope((root,))
        staged = webdev.StagedHistory(self.root / "staged")
        entries = list(webdev.history_entries(scope, set(), live=True))
        shutil.rmtree(root / "folder")
        (root / "swapped").unlink()
        os.mkfifo(root / "swapped")  # Opening it must not wait for a writer.
        with patch.object(webdev, "SETTLED_NS", 0):
            time.sleep(.05)
            staged.refresh(entries, True)
        self.assertEqual(len(staged.copies), 1)
        self.assertEqual([name for name, _ in staged.freeze(scope, set()).entries], ["root-0", "root-0/kept"])

    def test_copy_falls_back_when_the_file_system_cannot_share_blocks(self):
        source = self.root / "source"
        source.write_bytes(b"content")
        staged = webdev.StagedHistory(self.root / "staged")
        staged.clone = True
        for error, again in ((webdev.errno.EXDEV, True), (webdev.errno.EOPNOTSUPP, False)):
            with self.subTest(error=error), patch.object(webdev.fcntl, "ioctl", side_effect=OSError(error, "")):
                target = self.root / f"copy-{error}"
                staged.copy(source, target, False)
                self.assertEqual(target.read_bytes(), b"content")
                self.assertEqual(staged.clone, again)
        staged.clone = True
        with patch.object(webdev.fcntl, "ioctl", side_effect=OSError(webdev.errno.ENOSPC, "")), self.assertRaises(OSError):
            staged.copy(source, self.root / "copy-full", False)

    def test_any_failed_stage_leaves_writers_running_and_no_snapshot(self):
        request = self.history_fixture()
        store = Path(request["runtime"]) / "update/development-backups"
        hooks = self.root / "events"
        first = webdev.snapshot(request)["id"]
        before_pause, paused = [], ["pause", "resume"]
        for target, name, hook_calls in (
                (webdev.StagedHistory, "copy_ahead", before_pause), (webdev.StagedHistory, "freeze", paused),
                (webdev, "pinned_database", paused), (webdev, "recovery_program_paths", paused),
                (webdev, "dump_database", paused), (webdev, "archive_history", paused),
                (webdev, "archive_programs", paused), (webdev, "digest", paused), (webdev, "verify", paused),
                (webdev.os, "rename", paused)):
            for error in (OSError(28, "fixture"), webdev.Cancelled()):
                with self.subTest(stage=name, error=type(error).__name__):
                    hooks.unlink(missing_ok=True)
                    with patch.object(target, name, side_effect=error), self.assertRaises(type(error)):
                        webdev.snapshot(request)
                    self.assertEqual(hooks.read_text().splitlines() if hooks.exists() else [], hook_calls)
                    self.assertEqual(sorted(p.name for p in store.iterdir()), [".lock", first])
        self.assertEqual(webdev.snapshot(request)["retained"], 2)

    def test_low_space_is_refused_before_the_pause_with_both_sizes(self):
        request = self.history_fixture()
        request.update(operation="backup", result=str(self.root / "result.json"))
        usage = shutil.disk_usage(self.root)._replace(free=7)
        handlers = {s: signal.getsignal(s) for s in (signal.SIGINT, signal.SIGTERM)}
        self.addCleanup(lambda: [signal.signal(s, h) for s, h in handlers.items()])
        self.addCleanup(os.umask, os.umask(0o077))
        with patch.object(webdev.shutil, "disk_usage", return_value=usage), patch.object(sys, "argv", ["webdev.py"]), \
                patch.object(sys, "stdin", io.StringIO(json.dumps(request))), \
                self.assertRaisesRegex(ValueError, r"needs \d+ bytes free and has 7"):
            webdev.main()
        failure = json.loads((self.root / "failure.json").read_text())
        self.assertEqual((failure["reason"], failure["free_bytes"]), ("space", 7))
        size = sum(p.stat().st_size for p in Path(request["runtime"]).rglob("*") if p.is_file() and "update" not in p.parts)
        self.assertEqual(failure["need_bytes"], size)
        self.assertFalse((self.root / "events").exists())

    def test_hub_answers_pause_and_resume_around_the_final_copy(self):
        for refused in (False, True):
            with self.subTest(refused=refused):
                self.root = Path(tempfile.mkdtemp(dir=self.root))
                request = self.history_fixture()
                request["config"]["backup"] = {"builtin": True}
                requests, writers = os.pipe()
                acks, answers = os.pipe()
                seen = []
                def hub():
                    while message := os.read(requests, 1):
                        seen.append(message)
                        if refused:
                            os.close(answers)
                            return
                        if message == b"Q":
                            (Path(request["runtime"]) / "data/history.txt").write_text("written before the pause")
                        else:
                            (Path(request["runtime"]) / "data/history.txt").write_text("written after the pause")
                        os.write(answers, message)
                thread = threading.Thread(target=hub)
                thread.start()
                request.update(writers_fd=writers, writers_ack_fd=acks)
                store = Path(request["runtime"]) / "update/development-backups"
                if refused:
                    with self.assertRaisesRegex(ValueError, "did not pause"):
                        webdev.snapshot(request)
                    self.assertEqual([p.name for p in store.iterdir()], [".lock"])
                else:
                    path = store / webdev.snapshot(request)["id"]
                    with tarfile.open(path / "files.tar.gz") as archive:
                        self.assertEqual(archive.extractfile("root-0/data/history.txt").read(), b"written before the pause")
                os.close(writers)
                thread.join()
                self.assertEqual(seen, [b"Q"] if refused else [b"Q", b"R"])
                for fd in (requests, acks) if refused else (requests, acks, answers):
                    os.close(fd)

    def test_packaging_interrupt_releases_lock_and_keeps_last_recovery_point(self):
        request = self.history_fixture()
        store = Path(request["runtime"]) / "update/development-backups"
        first = webdev.snapshot(request)
        def interrupt(*args):
            self.assertEqual((self.root / "events").read_text().splitlines(), ["pause", "resume"] * 2)
            self.assertFalse((store / "coordination-pending.json").exists())
            raise webdev.Cancelled()
        with patch.object(webdev, "archive_programs", interrupt), self.assertRaises(webdev.Cancelled):
            webdev.snapshot(request)
        self.assertEqual(list(store.glob("snapshot-*")), [store / first["id"]])
        self.assertFalse(list(store.glob(".incomplete-*")))
        self.assertEqual(webdev.snapshot(request)["retained"], 2)

    def test_program_preimages_survive_atomic_replacement_and_reject_in_place_changes(self):
        request = self.history_fixture()
        program = Path(request["executables"]["personad"])
        original = program.read_bytes()
        replacement = self.root / "replacement"
        replacement.write_bytes(b"later install")
        request["config"]["backup"]["resume"] = ["mv", str(replacement), str(program)]
        receipt = webdev.snapshot(request)
        store = Path(request["runtime"]) / "update/development-backups"
        snapshot = store / receipt["id"]
        self.assertEqual(gzip.decompress((snapshot / "program-personad.gz").read_bytes()), original)
        self.assertEqual(program.read_bytes(), b"later install")

        request["config"]["backup"]["resume"] = [sys.executable, "-c",
            "import pathlib, sys; pathlib.Path(sys.argv[1]).write_bytes(b'changed in place')", str(program)]
        with self.assertRaisesRegex(ValueError, "installed program changed"):
            webdev.snapshot(request)
        self.assertEqual(list(store.glob("snapshot-*")), [snapshot])
        self.assertFalse(list(store.glob(".incomplete-*")))
        self.assertFalse((store / "coordination-pending.json").exists())

    def test_host_node_storage_and_recovery_with_both_v1_layouts(self):
        request = self.history_fixture()
        platform = "linux-amd64"
        nodes = self.root / "nodes"
        nodes.mkdir()
        request.update(platform=platform, from_commit="b" * 40, from_version="saved", from_build=123,
                       node_directory=str(nodes))
        original = Path(request["executables"]["personad"]).read_bytes()
        for layout in ("linked", "legacy", "different", "no-hard-links"):
            node = nodes / ("personad-" + platform)
            node.write_bytes(b"different node" if layout == "different" else original)
            unsupported = OSError(errno.EOPNOTSUPP, "fixture store has no hard links")
            with (patch.object(os, "link", side_effect=unsupported) if layout == "no-hard-links" else contextlib.nullcontext()):
                receipt = webdev.snapshot(request)
            path = Path(request["runtime"]) / "update/development-backups" / receipt["id"]
            package = path / ("node-" + platform + ".gz")
            program = path / "program-personad.gz"
            if layout == "legacy":
                # Older writers compressed the node separately, with its own gzip header and hash.
                package.unlink()
                with gzip.open(package, "wb") as stream:
                    stream.write(node.read_bytes())
                manifest = json.loads((path / "manifest.json").read_text())
                manifest["files"][package.name] = webdev.digest(package)
                (path / "manifest.json").write_text(json.dumps(manifest))
            self.assertEqual(package.samefile(program), layout == "linked")
            manifest = webdev.verify(path)
            # Follow the offline operator procedure using the recorded files and native hashes.
            for entry, expected in [(manifest["programs"]["personad"], original),
                                    (manifest["nodes"][platform], node.read_bytes())]:
                restored = gzip.decompress((path / entry["file"]).read_bytes())
                self.assertEqual(restored, expected)
                self.assertEqual(hashlib.sha256(restored).hexdigest(), entry["sha256"])
            work = self.root / layout
            work.mkdir()
            out = webdev.prepare_backup(dict(request, backup_id=receipt["id"], work=str(work), candidate=None))
            self.assertEqual(out["backup_policy_version"], webdev.BACKUP_POLICY_VERSION)
            self.assertEqual(gzip.decompress((Path(out["artifacts"]) / "personad-linux-amd64.gz").read_bytes()), original)

    def test_builtin_quiesce_custom_directory_and_retention(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        # The Hub paused the writers itself: no hooks, no coordination marker.
        directory = runtime / "backups/web-dev"
        request["config"]["backup"] = {"builtin": True, "directory": str(directory), "retain": 2}
        receipts = [webdev.snapshot(request) for _ in range(3)]
        snapshots = sorted(p for p in directory.iterdir() if webdev.NAME.fullmatch(p.name))
        self.assertEqual(len(snapshots), 2)
        self.assertEqual([p.name for p in snapshots], [r["id"] for r in receipts[-2:]])
        self.assertEqual(receipts[-1]["retained"], 2)
        self.assertFalse((runtime / "update/development-backups").exists())
        self.assertFalse((directory / "coordination-pending.json").exists())
        # A folder inside the runtime is never archived into the next snapshot.
        with tarfile.open(snapshots[-1] / "files.tar.gz") as archive:
            self.assertFalse(any("backups/web-dev" in member.name for member in archive))
        # The folder must be private.
        public = runtime / "public-snapshots"
        public.mkdir()
        public.chmod(0o755)
        request["config"]["backup"]["directory"] = str(public)
        with self.assertRaisesRegex(ValueError, "private"):
            webdev.snapshot(request)
        # Relative paths and an out-of-range retention are refused.
        for broken in ({"directory": "relative/dir"}, {"directory": str(directory), "retain": 51}):
            request["config"]["backup"] = dict(broken, builtin=True)
            with self.assertRaises(ValueError):
                webdev.snapshot(request)
        # Without the built-in pause, hooks are still required.
        request["config"]["backup"] = {}
        with self.assertRaisesRegex(ValueError, "quiesce"):
            webdev.snapshot(request)

    def test_existing_backslash_runtime_and_backup_directory(self):
        request = self.history_fixture()
        original_runtime = Path(request["runtime"])
        runtime = self.root / r"persona\prod"
        original_runtime.rename(runtime)
        request["runtime"] = str(runtime)
        recommended = runtime / "update" / "development-backups"
        request["config"]["backup"] = {"builtin": True, "directory": str(recommended)}
        receipt = webdev.snapshot(request)
        manifest = webdev.verify(recommended / receipt["id"])
        self.assertEqual(manifest["roots"], [str(runtime.resolve())])

        existing_store = self.root / r"existing\store"
        existing_store.mkdir(mode=0o700)
        request["config"]["backup"] = {"builtin": True, "directory": str(existing_store)}
        receipt2 = webdev.snapshot(request)
        webdev.verify(existing_store / receipt2["id"])

        for bad in (
            str(runtime / r"new\dir"),
            str(runtime / r"new\dir" / "snapshots"),
            str(runtime) + "//update/development-backups",
            str(runtime / "update" / ".." / "escape"),
            str(runtime / "bad\x00dir"),
        ):
            request["config"]["backup"] = {"builtin": True, "directory": bad}
            with self.assertRaisesRegex(ValueError, "invalid backup directory"):
                webdev.backup_store(request)

    def test_builtin_quiesce_refuses_extra_sources_and_other_local_managers(self):
        request = self.history_fixture()
        external = dict(request["config"]["backup"])
        runtime = Path(request["runtime"])
        extra_root = self.root / "extra-root"
        extra_root.mkdir()
        (extra_root / "note.txt").write_text("extra")

        # Built-in pause refuses extra_databases and extra_roots.
        for extra in ({"extra_databases": ["extra-db"]}, {"extra_roots": [str(extra_root)]}):
            request["config"]["backup"] = dict(extra, builtin=True)
            with self.assertRaisesRegex(ValueError, "built-in writer pause"):
                webdev.snapshot(request)

        # Built-in pause refuses another local manager even with no owned machines.
        other = runtime / "managers" / "m-other"
        other.mkdir(parents=True)
        (other / "manager.json").write_text(json.dumps({"database_url": "other-manager-db"}))
        (other / "secret.key").write_text("independent Manager key")
        request["config"]["backup"] = {"builtin": True}
        with self.assertRaisesRegex(ValueError, "other local managers"):
            webdev.snapshot(request)

        # External quiesce/resume hooks still work with extra sources and another local manager.
        request["config"]["backup"] = dict(external, extra_databases=["extra-db"], extra_roots=[str(extra_root)])
        receipt = webdev.snapshot(request)
        manifest = webdev.verify(runtime / "update/development-backups" / receipt["id"])
        self.assertEqual(manifest["databases"], 3)
        self.assertIn(str(extra_root.resolve()), manifest["roots"])
        prefix = f"root-{manifest['roots'].index(str(runtime.resolve()))}/managers/m-other"
        with tarfile.open(runtime / "update/development-backups" / receipt["id"] / "files.tar.gz") as archive:
            self.assertEqual(archive.extractfile(prefix + "/secret.key").read(), b"independent Manager key")

    def test_store_may_not_be_or_contain_a_collected_root(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        # The store and everything below it leave the archive: a store that is
        # the runtime, or holds it, would drop what the snapshot is for.
        for store in (runtime, runtime.parent):
            request["config"]["backup"] = {"builtin": True, "directory": str(store)}
            with self.assertRaisesRegex(ValueError, "may not be the runtime or contain"):
                webdev.snapshot(request)
        self.assertFalse((runtime / "update" / "development-backups").exists())

        extra = runtime / "operator-data/extra"
        extra.mkdir(parents=True)
        request["config"]["backup"] = {"quiesce": ["unused"], "resume": ["unused"],
                            "directory": str(extra.parent), "extra_roots": [str(extra)]}
        with self.assertRaisesRegex(ValueError, "contain a collected root"):
            webdev.preflight(request)

    def test_apply_backup_stages_only_saved_programs_and_preserves_live_data(self):
        request = self.history_fixture()
        request.update(from_version="web-dev-old", from_commit="b"*40, from_build=202611120001,
                       from_updated_at="2026-11-12T10:00:00Z", platform="linux-amd64")
        node_dir = self.root / "nodes"
        node_dir.mkdir()
        node = node_dir / "personad-linux-arm64"
        node.write_bytes(b"old arm64 node")
        (node_dir / "personad-linux-arm64.version").write_text("web-dev-old\n")
        (node_dir / "personad-windows-amd64").write_bytes(b"another version")
        (node_dir / "personad-windows-amd64.version").write_text("other-version")
        (node_dir / "personad-darwin-arm64").symlink_to(node)
        request["node_directory"] = str(node_dir)
        receipt = webdev.snapshot(request)
        manifest = webdev.verify(Path(request["runtime"])/"update/development-backups"/receipt["id"])
        self.assertEqual(set(manifest["nodes"]), {"linux-arm64"})
        for _ in range(2):
            webdev.snapshot(request)
        runtime = Path(request["runtime"])
        current = {runtime/"data/history.txt": b"new messages", runtime/"secret.key": b"current key",
                   self.root/"database.json": b"current database", self.root/"personad": b"current program",
                   runtime/"web/index.html": b"current web override"}
        for file, content in current.items():
            file.write_bytes(content)
        versions = webdev.backups(request)["backups"]
        self.assertEqual(len(versions), 3)
        self.assertEqual(versions[0]["commit"], "b"*40)  # Saved version, not the attempted target.
        self.assertEqual(versions[0]["updated_at"], request["from_updated_at"])
        self.assertNotIn("effective-fixture-database", json.dumps(versions))
        work = self.root/"prepare"
        work.mkdir()
        # Preparation must neither restore a database nor pause current writers.
        self.tool("pg_restore", "raise SystemExit('must not restore data')\n")
        events = (self.root/"events").read_bytes()
        progress = []
        clock = iter(range(100))
        with patch.object(webdev.time, "monotonic", side_effect=lambda: next(clock)):
            built = webdev.prepare_backup(dict(request, work=str(work), backup_id=receipt["id"],
                                               candidate={"commit":"b"*40}, version="web-dev-old", build=202611120001,
                                               platforms=["linux-amd64", "linux-arm64"]),
                                          webdev.Progress("applying_backup", progress.append))
        artifacts = Path(built["artifacts"])
        self.assertEqual({p["step"] for p in progress}, {"verify_snapshot", "prepare_artifacts"})
        self.assertGreater(max(p.get("bytes_per_second", 0) for p in progress if p["step"] == "prepare_artifacts"), 0)
        self.assertEqual(progress[-1]["item_total"], 2)
        self.assertEqual(progress[-1]["item_done"], 2)
        self.assertEqual(progress[-1]["bytes_done"], sum(p.stat().st_size for p in artifacts.iterdir()))
        self.assertEqual(progress[-1]["bytes_done"], progress[-1]["bytes_total"])
        self.assertNotIn(str(self.root), json.dumps(progress))
        self.assertEqual(gzip.decompress((artifacts/"personad-linux-amd64.gz").read_bytes()), b"fixture installed program")
        self.assertEqual(gzip.decompress((artifacts/"personad-linux-arm64.gz").read_bytes()), b"old arm64 node")
        self.assertEqual((self.root/"events").read_bytes(), events)
        for file, content in current.items():
            self.assertEqual(file.read_bytes(), content)
        with self.assertRaisesRegex(ValueError, "required Node platform"):
            webdev.prepare_backup(dict(request, work=str(work), backup_id=receipt["id"],
                                       platforms=["darwin-arm64"], candidate=None))
        self.tool("pg_restore", "import pathlib,sys\nassert pathlib.Path(sys.argv[-1]).read_bytes().startswith(b'PGDMP')\n")
        webdev.snapshot(request)  # Rotating the selected oldest snapshot keeps staged programs usable.
        self.assertFalse((runtime/"update/development-backups"/receipt["id"]).exists())
        self.assertEqual(gzip.decompress((artifacts/"personad-linux-amd64.gz").read_bytes()), b"fixture installed program")
        with self.assertRaises(ValueError):
            webdev.prepare_backup(dict(request, work=str(work), backup_id="../outside"))
        snapshot = runtime/"update/development-backups"/versions[0]["id"]
        (snapshot/"program-personad.gz").write_bytes(b"corrupt")
        with self.assertRaisesRegex(ValueError, "checksum"):
            webdev.prepare_backup(dict(request, work=str(work), backup_id=snapshot.name))

    def test_assistant_tmp_is_excluded_and_restore_keeps_live_tmp(self):
        request = self.history_fixture()
        request.update(from_version="web-dev-old", from_commit="b"*40, from_build=202611120001,
                       from_updated_at="2026-11-12T10:00:00Z", platform="linux-amd64")
        runtime = Path(request["runtime"])
        kept = {
            "assistant/AGENTS.md": b"assistant instructions",
            "assistant-m-a1b2c3/AGENTS.md": b"manager instructions",
        }
        live_tmp = {
            "assistant/tmp/clone/repo/.git/HEAD": b"temporary clone",
            "assistant-m-a1b2c3/tmp/clone/file": b"manager temporary clone",
        }
        for name, content in {**kept, **live_tmp}.items():
            path = runtime / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        receipt = webdev.snapshot(request)
        snapshot = runtime / "update/development-backups" / receipt["id"]
        webdev.verify(snapshot)
        with tarfile.open(snapshot / "files.tar.gz") as archive:
            names = set(archive.getnames())
            for name, content in kept.items():
                self.assertEqual(archive.extractfile("root-0/" + name).read(), content)
            for name in live_tmp:
                self.assertNotIn("root-0/" + name, names)
        # Archiving never removes live temporary files.
        for name, content in live_tmp.items():
            self.assertEqual((runtime / name).read_bytes(), content)
        # Preparing the update restore stages programs only and leaves runtime state untouched.
        work = self.root / "prepare"
        work.mkdir()
        staged = webdev.prepare_backup(dict(request, work=str(work), backup_id=receipt["id"], candidate=None))
        self.assertEqual(staged["backup_policy_version"], webdev.BACKUP_POLICY_VERSION)
        for name, content in live_tmp.items():
            self.assertEqual((runtime / name).read_bytes(), content)
        # Offline history extraction writes only archived members and never creates the tmp trees.
        destination = self.root / "restored"
        webdev.extract_history(snapshot, destination)
        restored = destination / "root-0"
        for name, content in kept.items():
            self.assertEqual((restored / name).read_bytes(), content)
        for name in live_tmp:
            self.assertFalse((restored / name).exists())

    def test_stale_staging_is_removed_only_under_lock_without_recovery_marker(self):
        request = self.history_fixture()
        store = Path(request["runtime"]) / "update/development-backups"
        store.mkdir(parents=True, mode=0o700)
        stale = store / ".incomplete-earlier"
        stale.mkdir()
        outside = self.root / "keep"
        outside.mkdir()
        (stale / "link").symlink_to(outside)
        (store / ".incomplete-link").symlink_to(outside)
        marker = store / "coordination-pending.json"
        with (store / ".lock").open("a") as lock:
            webdev.lock_backup(lock)
            with self.assertRaisesRegex(ValueError, "another backup"):
                webdev.preflight(request)
            self.assertTrue(stale.is_dir())
        marker.touch()
        events = []
        with self.assertRaisesRegex(ValueError, "coordination"):
            webdev.snapshot(request, webdev.Progress("backing_up", events.append))
        self.assertEqual([e["step"] for e in events], ["preflight"])
        self.assertTrue(stale.is_dir())
        marker.unlink()
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            receipt = webdev.snapshot(request)
        self.assertIn("removed an incomplete snapshot", output.getvalue())
        self.assertFalse(stale.exists())
        self.assertTrue(outside.is_dir())
        self.assertTrue((store / ".incomplete-link").is_symlink())
        self.assertEqual(receipt["retained"], 1)

    def test_failed_verification_cleans_staging_and_preserves_published_snapshots(self):
        request = self.history_fixture()
        first = webdev.snapshot(request)
        store = Path(request["runtime"]) / "update/development-backups"
        with patch.object(webdev, "verify", side_effect=ValueError("invalid snapshot")), self.assertRaises(ValueError):
            webdev.snapshot(request)
        self.assertEqual(list(store.glob(".incomplete-*")), [])
        self.assertEqual([p.name for p in store.glob("snapshot-*")], [first["id"]])
        self.assertEqual(webdev.snapshot(request)["retained"], 2)

    def test_resume_failure_and_unknown_coordination_block_retry(self):
        request = self.history_fixture()
        request["config"]["backup"]["resume"] = [self.tool("resume-fails", "raise SystemExit(2)\n")]
        with self.assertRaises(subprocess.CalledProcessError):
            webdev.snapshot(request)
        with self.assertRaisesRegex(ValueError,"coordination needs recovery"):
            webdev.snapshot(request)

    def test_backup_and_resume_failures_both_reach_private_log(self):
        request = self.history_fixture()
        self.tool("psql", "raise SystemExit(7)\n")
        request["config"]["backup"]["resume"] = [self.tool("resume-fails", "raise SystemExit(2)\n")]
        log = io.StringIO()
        with contextlib.redirect_stderr(log), self.assertRaises(subprocess.CalledProcessError) as caught:
            webdev.snapshot(request)
        self.assertEqual(caught.exception.returncode, 2)
        self.assertEqual(caught.exception.__cause__.returncode, 7)
        self.assertIn("snapshot failed: CalledProcessError (exit 7)", log.getvalue())
        self.assertIn("resume failed: CalledProcessError (exit 2)", log.getvalue())
        self.assertNotIn("effective-fixture-database", log.getvalue())
        store = Path(request["runtime"])/"update/development-backups"
        self.assertTrue((store/"coordination-pending.json").exists())
        self.assertEqual(list(store.glob("snapshot-*")), [])

    def test_snapshot_and_prepare_report_lock_contention(self):
        request = self.history_fixture()
        receipt = webdev.snapshot(request)
        store = Path(request["runtime"])/"update/development-backups"
        with (store/".lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            for operation, payload in [(webdev.snapshot, request), (webdev.prepare_backup, dict(request, backup_id=receipt["id"]))]:
                with self.subTest(operation=operation.__name__), self.assertRaisesRegex(ValueError, "another backup or prepare is in progress"):
                    operation(payload)

    def test_real_writer_is_quiesced_across_the_database_and_history_capture(self):
        request = self.history_fixture()
        runtime = Path(request["runtime"])
        pause, paused, ready = self.root/"pause", self.root/"paused", self.root/"writer-ready"
        writer = self.root/"writer.py"
        writer.write_text('''import pathlib,sys,time
root,pause,paused,db,ready=map(pathlib.Path,sys.argv[1:])
counter=0
while True:
    if pause.exists():
        paused.touch()
        while pause.exists(): time.sleep(.002)
        paused.unlink(missing_ok=True)
    counter+=1
    (root/'data/history.txt').write_text(str(counter))
    db.write_text(str(counter))
    if counter == 1: ready.touch()
    time.sleep(.002)
''')
        process = subprocess.Popen([sys.executable, "-BS", str(writer), str(runtime), str(pause), str(paused), str(self.root/"database.json"), str(ready)])

        def stop_writer():
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=10)

        self.addCleanup(stop_writer)
        # The byte comparison requires the writer's first completed paired write.
        self.wait_file(ready, process)
        hook = self.tool("coordinate", '''import pathlib,sys,time
pause,paused=map(pathlib.Path,sys.argv[1:3])
if sys.argv[3]=='pause': pause.touch()
else: pause.unlink(missing_ok=True)
for _ in range(1000):
    if paused.exists()==(sys.argv[3]=='pause'): break
    time.sleep(.002)
else: raise SystemExit(3)
''')
        request["config"]["backup"].update(quiesce=[hook,str(pause),str(paused),"pause"],resume=[hook,str(pause),str(paused),"resume"])
        receipt = webdev.snapshot(request)
        path = runtime / "update/development-backups" / receipt["id"]
        with tarfile.open(path/"files.tar.gz") as archive:
            history = archive.extractfile("root-0/data/history.txt").read()
        self.assertEqual((path/"database-0.dump").read_bytes()[5:], history)
        self.assertFalse(pause.exists())
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            if process.poll() is not None:
                self.fail("writer exited before resuming")
            live_history = (runtime/"data/history.txt").read_bytes()
            live_database = (self.root/"database.json").read_bytes()
            if live_history not in (b"", history) and live_history == live_database:
                break
            time.sleep(.01)
        else:
            self.fail("writer did not resume paired writes")

    def test_snapshot_excludes_hub_meeting_audio_from_knowledge_bases(self):
        rec_id = "0f8fad5b-d9cb-469f-a165-70867728950e"
        for layout in ("default", "external-kb", "extra-manager"):
            with self.subTest(layout=layout), tempfile.TemporaryDirectory(dir=self.root) as directory:
                previous_root = self.root
                self.root = Path(directory)
                try:
                    request = self.history_fixture()
                    runtime = Path(request["runtime"])
                    if layout == "default":
                        kb = runtime / "data"
                        root_prefix = "root-0/data"
                    elif layout == "external-kb":
                        kb = self.root / "external-kb"
                        kb.mkdir()
                        manager_dir = runtime / "managers/assistant"
                        manager_dir.mkdir(parents=True)
                        (manager_dir / "manager.json").write_text(json.dumps({"kb_dir": str(kb)}))
                        root_prefix = None
                    else:
                        extra_mgr = runtime / "managers/m-extra"
                        extra_mgr.mkdir(parents=True)
                        (extra_mgr / "manager.json").write_text(json.dumps({"database_url": "extra-db"}))
                        kb = extra_mgr / "data"
                        root_prefix = "root-0/managers/m-extra/data"

                    audio_files = [
                        kb / f"recordings/{rec_id}/attachments/audio/0.pcm",
                        kb / f"recordings/{rec_id}/attachments/audio/index.json",
                        kb / "recordings/sample-meeting/attachments/audio/marker.bin",
                    ]
                    for path in audio_files:
                        path.parent.mkdir(parents=True, exist_ok=True)
                        path.write_bytes(b"ephemeral-audio-" + path.name.encode())
                    (kb / ".search").mkdir()
                    (kb / ".search/index").write_text("derived index")

                    kept_files = {
                        f"recordings/{rec_id}/meta.json": b'{"id":"' + rec_id.encode() + b'"}',
                        f"recordings/{rec_id}/hub_segments.json": b'{"rev":1}',
                        f"recordings/{rec_id}/attachments/p1.jpg": b"meeting-photo",
                        f"recordings/{rec_id}/attachments/audio.jpg": b"photo-named-audio",
                        "chats/c1/attachments/audio/note.ogg": b"chat-audio-attachment",
                    }
                    for rel, body in kept_files.items():
                        target = kb / rel
                        target.parent.mkdir(parents=True, exist_ok=True)
                        target.write_bytes(body)

                    receipt = webdev.snapshot(request)
                    snapshot = runtime / "update/development-backups" / receipt["id"]
                    with tarfile.open(snapshot / "files.tar.gz") as archive:
                        names = archive.getnames()
                    if root_prefix is None:
                        manifest = json.loads((snapshot / "manifest.json").read_text())
                        root_prefix = f"root-{manifest['roots'].index(str(kb.resolve()))}"
                    for name in names:
                        if f"{root_prefix}/recordings/" in name and ("/attachments/audio/" in name or name.endswith("/attachments/audio")):
                            self.fail(f"development snapshot contains hub meeting audio member {name}")
                    for rel in kept_files:
                        self.assertIn(f"{root_prefix}/{rel}", names)
                    self.assertFalse(any(name.startswith(f"{root_prefix}/.search") for name in names))

                    destination = self.root / "extracted"
                    webdev.extract_history(snapshot, destination)
                    restored_kb = destination / root_prefix
                    for rel, body in kept_files.items():
                        self.assertEqual((restored_kb / rel).read_bytes(), body)
                    self.assertFalse((restored_kb / f"recordings/{rec_id}/attachments/audio").exists())
                    self.assertFalse((restored_kb / "recordings/sample-meeting/attachments/audio").exists())
                finally:
                    self.root = previous_root

    def test_snapshot_excludes_outbound_compose_telemetry_from_knowledge_bases(self):
        for layout in ("default", "external-kb", "extra-manager"):
            with self.subTest(layout=layout), tempfile.TemporaryDirectory(dir=self.root) as directory:
                previous_root = self.root
                self.root = Path(directory)
                try:
                    request = self.history_fixture()
                    runtime = Path(request["runtime"])
                    if layout == "default":
                        kb = runtime / "data"
                        root_prefix = "root-0/data"
                    elif layout == "external-kb":
                        kb = self.root / "external-kb"
                        kb.mkdir()
                        manager_dir = runtime / "managers/assistant"
                        manager_dir.mkdir(parents=True)
                        (manager_dir / "manager.json").write_text(json.dumps({"kb_dir": str(kb)}))
                        root_prefix = None
                    else:
                        extra_mgr = runtime / "managers/m-extra"
                        extra_mgr.mkdir(parents=True)
                        (extra_mgr / "manager.json").write_text(json.dumps({"database_url": "extra-db"}))
                        kb = extra_mgr / "data"
                        root_prefix = "root-0/managers/m-extra/data"

                    kb.mkdir(parents=True, exist_ok=True)
                    for name in ("outbound_compose.jsonl", "outbound_compose.jsonl.1", "outbound_doc_writes.jsonl", "outbound_doc_writes.jsonl.1"):
                        (kb / name).write_text('{"mode":"shadow","outcome":"composed"}\n')
                    nested = kb / "notes/outbound_compose.jsonl"
                    nested.parent.mkdir(parents=True, exist_ok=True)
                    nested.write_bytes(b"user note with matching basename")
                    nested_doc = kb / "notes/outbound_doc_writes.jsonl"
                    nested_doc.write_bytes(b"user doc ledger note kept")

                    receipt = webdev.snapshot(request)
                    snapshot = runtime / "update/development-backups" / receipt["id"]
                    manifest = webdev.verify(snapshot)
                    self.assertIn("outbound_compose.jsonl*", manifest["backup_scope"]["knowledge_exclusions"])
                    self.assertIn("outbound_doc_writes.jsonl*", manifest["backup_scope"]["knowledge_exclusions"])
                    with tarfile.open(snapshot / "files.tar.gz") as archive:
                        names = set(archive.getnames())
                    if root_prefix is None:
                        root_prefix = f"root-{manifest['roots'].index(str(kb.resolve()))}"
                    self.assertNotIn(f"{root_prefix}/outbound_compose.jsonl", names)
                    self.assertNotIn(f"{root_prefix}/outbound_compose.jsonl.1", names)
                    self.assertNotIn(f"{root_prefix}/outbound_doc_writes.jsonl", names)
                    self.assertNotIn(f"{root_prefix}/outbound_doc_writes.jsonl.1", names)
                    self.assertIn(f"{root_prefix}/notes/outbound_compose.jsonl", names)
                    self.assertIn(f"{root_prefix}/notes/outbound_doc_writes.jsonl", names)

                    destination = self.root / "extracted"
                    webdev.extract_history(snapshot, destination)
                    restored_kb = destination / root_prefix
                    self.assertFalse((restored_kb / "outbound_compose.jsonl").exists())
                    self.assertFalse((restored_kb / "outbound_compose.jsonl.1").exists())
                    self.assertFalse((restored_kb / "outbound_doc_writes.jsonl").exists())
                    self.assertFalse((restored_kb / "outbound_doc_writes.jsonl.1").exists())
                    self.assertEqual((restored_kb / "notes/outbound_compose.jsonl").read_bytes(), b"user note with matching basename")
                    self.assertEqual((restored_kb / "notes/outbound_doc_writes.jsonl").read_bytes(), b"user doc ledger note kept")
                finally:
                    self.root = previous_root

    def test_libpq_candidates_discovers_library_beside_symlinked_pg_dump(self):
        cases = (
            ("darwin", "lib/libpq.5.dylib"),
            ("darwin", "lib/postgresql/libpq.5.dylib"),
            ("linux", "lib/libpq.so.5"),
            ("linux", "lib/postgresql/libpq.so.5"),
        )
        for platform, rel_lib in cases:
            with self.subTest(platform=platform, rel_lib=rel_lib), tempfile.TemporaryDirectory(dir=self.root) as directory:
                base = Path(directory)
                cellar = base / "cellar/postgresql@18/18.7"
                tool_bin = cellar / "bin/pg_dump"
                tool_bin.parent.mkdir(parents=True)
                tool_bin.write_text("#!/bin/sh\n")
                tool_bin.chmod(0o755)
                lib_file = cellar / rel_lib
                lib_file.parent.mkdir(parents=True)
                lib_file.write_bytes(b"fake-libpq")

                shim_bin = base / "local/bin"
                shim_bin.mkdir(parents=True)
                (shim_bin / "pg_dump").symlink_to(tool_bin)

                with patch.object(webdev.ctypes.util, "find_library", return_value=None), \
                     patch.object(webdev.sys, "platform", platform), \
                     patch.dict(os.environ, {"PATH": str(shim_bin)}, clear=False):
                    candidates = webdev.libpq_candidates()
                want = str(lib_file.resolve())
                self.assertIn(want, candidates)
                self.assertEqual(candidates[0], want)
                if platform == "linux":
                    self.assertIn("libpq.so.5", candidates)

    def test_libpq_candidates_prefers_resolved_prefix_and_ignores_relative_path(self):
        with tempfile.TemporaryDirectory(dir=self.root) as directory:
            base = Path(directory)
            cellar = base / "cellar/postgresql@18/18.7"
            tool_bin = cellar / "bin/pg_dump"
            tool_bin.parent.mkdir(parents=True)
            tool_bin.write_text("#!/bin/sh\n")
            tool_bin.chmod(0o755)
            cellar_lib = cellar / "lib/postgresql/libpq.5.dylib"
            cellar_lib.parent.mkdir(parents=True)
            cellar_lib.write_bytes(b"cellar-libpq")

            shim_prefix = base / "local"
            shim_bin = shim_prefix / "bin"
            shim_bin.mkdir(parents=True)
            (shim_bin / "pg_dump").symlink_to(tool_bin)
            unrelated_lib = shim_prefix / "lib/libpq.5.dylib"
            unrelated_lib.parent.mkdir(parents=True)
            unrelated_lib.write_bytes(b"unrelated-libpq")

            with patch.object(webdev.ctypes.util, "find_library", return_value=None), \
                 patch.object(webdev.sys, "platform", "darwin"), \
                 patch.dict(os.environ, {"PATH": str(shim_bin)}, clear=False):
                candidates = webdev.libpq_candidates()
            self.assertEqual(candidates[0], str(cellar_lib.resolve()))
            self.assertTrue(all(Path(c).is_absolute() for c in candidates))

    def test_load_libpq_falls_through_broken_candidate_and_fails_cleanly_when_absent(self):
        fake = type("FakePQ", (), {"PQconninfoParse": object(), "PQconninfoFree": object(), "PQfreemem": object()})()
        calls = []

        def fake_cdll(path):
            calls.append(path)
            if path == "/broken/libpq.dylib":
                raise OSError("wrong architecture")
            return fake

        with patch.object(webdev, "libpq_candidates", return_value=["/broken/libpq.dylib", "/good/libpq.5.dylib"]), \
             patch.object(webdev.ctypes, "CDLL", side_effect=fake_cdll):
            self.assertIs(webdev.load_libpq(), fake)
        self.assertEqual(calls, ["/broken/libpq.dylib", "/good/libpq.5.dylib"])

        with patch.object(webdev, "libpq_candidates", return_value=[]):
            with self.assertRaises(webdev.BackupValidationError) as ctx:
                webdev.load_libpq()
        self.assertEqual(ctx.exception.reason, "missing")

    def test_database_environment_parses_dsn_when_find_library_returns_none(self):
        with patch.object(webdev.ctypes.util, "find_library", return_value=None):
            try:
                webdev.load_libpq()
            except webdev.BackupValidationError:
                self.skipTest("host has no loadable libpq beside PostgreSQL tools")
            env = webdev.database_environment("postgresql://alice:s%40cret@127.0.0.1:5432/persona?sslmode=disable")
        self.assertEqual(env.get("PGUSER"), "alice")
        self.assertEqual(env.get("PGPASSWORD"), "s@cret")
        self.assertEqual(env.get("PGHOST"), "127.0.0.1")
        self.assertEqual(env.get("PGPORT"), "5432")
        self.assertEqual(env.get("PGDATABASE"), "persona")
        self.assertEqual(env.get("PGSSLMODE"), "disable")


if __name__ == "__main__":
    unittest.main()
