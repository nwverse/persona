#!/usr/bin/env python3
"""Every official Go extension reports the version of the manifest it embeds.

An automatic patch release changes only that manifest, through the build overlay of package.sh. A program with a
version of its own then answers the handshake with the old one, and the hub refuses the package (#44029).

In source mode each program is built for this machine only, with the manifest overlaid the way package.sh does it and with an SDK whose
Serve prints the program's version and exits. No extension code past that point runs: no hub, settings or network.

Usage: python3 -I scripts/extensions/check-program-version.py [<extension id>...]   (all of them without ids)
       python3 -I scripts/extensions/check-program-version.py --published <payload> <plan> <platform>

Published mode runs only on isolated runners without signing or publication credentials. It exercises the actual
archive's initialize response, including a compatible release that was not built in this run.
"""
import io
import json
import os
import pathlib
import select
import subprocess
import sys
import tarfile
import tempfile
import time

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import catalog
import manifest as manifests
import oci

ROOT = HERE.parent.parent
SDK = ROOT / "sdk/go/ext/ext.go"
SERVE = "func Serve(ctx context.Context, in io.Reader, out io.Writer, prog Program) error {\n"
VERSION = "99.0.1"


def programs(manifest):
    """The arguments of each program package.sh builds with Go: a command that is a platform map."""
    sides = [manifest.get("runtime") or {}, manifest.get("node") or {}]
    return [side.get("args") or [] for side in sides if isinstance(side.get("command"), dict)]


def reported(id, manifest, sdk, tmp):
    """What each program of the extension says its version is, or why it says nothing."""
    source = pathlib.Path(manifests.path(id)).resolve()
    overlaid = tmp / "persona-extension.json"
    overlaid.write_text(json.dumps(dict(manifest, version=VERSION), ensure_ascii=False), encoding="utf-8")
    overlay = tmp / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(source): str(overlaid), str(SDK): str(sdk)}}), encoding="utf-8")
    binary = tmp / "program"
    build = subprocess.run(["go", "-C", source.parent, "build", "-buildvcs=false", "-ldflags=-s -w",
                            "-overlay", overlay, "-o", binary, "."],
                           env=dict(os.environ, CGO_ENABLED="0"), capture_output=True, text=True)
    if build.returncode:
        return ["does not build: " + build.stderr.strip()]
    env = {"PATH": os.environ["PATH"], "HOME": str(tmp), "TMPDIR": str(tmp),
           "PERSONA_EXTENSION_ID": id, "PERSONA_EXTENSION_DIR": str(source.parent),
           "PERSONA_EXTENSION_DATA": str(tmp), "PERSONA_EXTENSION_SOCKET": str(tmp / "s")}
    answers = []
    for args in programs(manifest):
        run = subprocess.run([binary, *args], env=env, cwd=tmp, stdin=subprocess.DEVNULL,
                             capture_output=True, text=True, timeout=30)
        answers.append(run.stdout if run.returncode == 0 else f"exit {run.returncode}: {run.stderr.strip()}")
    return answers


def _reply_reverse_request(proc, frame):
    req_id = frame.get("id")
    if req_id is None:
        return
    if frame.get("method") == "connector.secrets.load":
        response = {"id": req_id, "result": {"data": ""}}
    else:
        response = {"id": req_id, "error": {"code": "unknown_method", "message": "not available during handshake check"}}
    try:
        os.write(proc.stdin.fileno(), json.dumps(response, separators=(",", ":")).encode() + b"\n")
    except OSError:
        pass


def _read_initialize_reply(proc, name, platform, timeout=30):
    fd = proc.stdout.fileno()
    buf = bytearray()
    deadline = time.monotonic() + timeout
    while True:
        while b"\n" in buf:
            line, _, rest = buf.partition(b"\n")
            buf = bytearray(rest)
            if not line.strip():
                continue
            frame = catalog.loads(line)
            if not isinstance(frame, dict):
                raise ValueError(f"{name} {platform}: invalid initialize frame")
            # Ignore concurrent extension events ({"event": ...}) and reverse RPC requests
            # ({"id": ..., "method": ...}) while awaiting our initialize reply.
            if "method" in frame or "event" in frame:
                if "method" in frame:
                    _reply_reverse_request(proc, frame)
                if time.monotonic() >= deadline:
                    raise ValueError(f"{name} {platform}: initialize timed out")
                continue
            return frame
        remaining = deadline - time.monotonic()
        if remaining <= 0 or not select.select([fd], [], [], remaining)[0]:
            raise ValueError(f"{name} {platform}: initialize timed out")
        chunk = os.read(fd, 65536)
        if not chunk:
            if buf.strip():
                frame = catalog.loads(bytes(buf))
                if isinstance(frame, dict) and "method" not in frame and "event" not in frame:
                    return frame
            raise ValueError(f"{name} {platform}: exited before answering initialize")
        buf.extend(chunk)


def check_handshake(data, manifest, platform, build):
    runtime = manifest.get("runtime") or {}
    command = runtime.get("command")
    if not command or runtime.get("rpc") == "none":
        return  # No process handshake for declarative extensions or SDK-managed source bundles.
    if isinstance(command, dict):
        command = command[platform]
    name, version = manifest["id"], manifest["version"]
    with tempfile.TemporaryDirectory(prefix="pv-") as directory:
        tmp = pathlib.Path(directory).resolve()
        root = tmp / name
        # Only archives already checked by the anonymous catalog job reach this runner.
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
            archive.extractall(tmp, filter="data")
        env = {"PATH": os.environ["PATH"], "HOME": str(tmp), "TMPDIR": str(tmp),
               "PERSONA_EXTENSION_ID": name, "PERSONA_EXTENSION_DIR": str(root),
               "PERSONA_EXTENSION_DATA": str(tmp), "PERSONA_EXTENSION_SOCKET": str(tmp / "s")}
        if name == "recording":
            # Recording fails closed in Init unless the host grants its three local bridge envs.
            bridge_sock = str(tmp / "bridge.sock")
            env.update({
                "PERSONA_SESSION_BRIDGE_SOCKET": bridge_sock,
                "PERSONA_SESSION_BRIDGE_TOKEN": "handshake-check",
                "PERSONA_AUDIO_BRIDGE_SOCKET": bridge_sock,
                "PERSONA_AUDIO_BRIDGE_TOKEN": "handshake-check",
                "PERSONA_TRANSCRIPTION_BRIDGE_SOCKET": bridge_sock,
                "PERSONA_TRANSCRIPTION_BRIDGE_TOKEN": "handshake-check",
            })
        info = {"id": name, "version": version, "dir": str(root), "data_dir": str(tmp)}
        config = {}
        params = {"protocol": 1, "hub": {"build": build, "timezone": "UTC"}, "config": config,
                  "extension": info, "plugin": info}
        node_machines = (manifest.get("node") or {}).get("machines")
        if isinstance(node_machines, str) and node_machines:
            config[node_machines] = ["handshake-machine"]
            active = {
                point: [item["id"] for item in items if isinstance(item, dict) and item.get("id")]
                for point, items in (manifest.get("contributes") or {}).items()
                if isinstance(items, list)
            }
            if active:
                params["active"] = active
        request = {"id": "version", "method": "initialize", "params": params}
        with subprocess.Popen([root / command, *runtime.get("args", [])], cwd=root, env=env,
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as proc:
            try:
                proc.stdin.write(json.dumps(request).encode() + b"\n")
                proc.stdin.flush()
                reply = _read_initialize_reply(proc, name, platform)
            finally:
                proc.kill()
        result = reply.get("result") or {}
        if (reply.get("id") != "version" or result.get("protocol") != 1 or result.get("id") != name
                or result.get("version") != version):
            raise ValueError(f"{name} {platform}: expected {version}, initialize reported {result.get('version')!r}")
        print(f"{name} {platform}: initialize reported {version}")


def check_published(body, plan, platform):
    build = catalog.released_build()
    changed = {entry["manifest"]["id"] for entry in plan["entries"]}
    # Removing a deferred release can make a signed fallback the current release.
    failed = {item["id"] for item in plan.get("failed_extensions", ())}
    changed.update(name for name, _ in catalog.WITHDRAWN if name in failed)
    for entry in body["extensions"]:
        name = entry["manifest"]["id"]
        release, package = catalog.selected_package([*entry.get("releases", ()), entry], build, platform)
        if release is None or (name not in changed and release is catalog.current_release(entry)):
            continue
        manifest = release["manifest"]
        repo = oci.repository(name)
        if isinstance(package.get("url"), str) and package["url"].startswith("oci:"):
            repo, _ = oci.parse_url_with_repo(package["url"], name)
        oci.verify_package(oci.Registry(repo), name, manifest["version"], package,
                           archive_validator=lambda data: check_handshake(data, manifest, platform, build))


def main():
    if sys.argv[1:2] == ["--published"]:
        payload, plan, platform = sys.argv[2:]
        if platform not in catalog.HUB_PLATFORMS:
            raise ValueError("unsupported Hub platform")
        check_published(catalog.loads(pathlib.Path(payload).read_bytes()),
                        catalog.loads(pathlib.Path(plan).read_bytes()), platform)
        return 0
    text = SDK.read_text(encoding="utf-8")
    if text.count(SERVE) != 1:
        raise SystemExit(f"{SDK.relative_to(ROOT)}: Serve is not where this check looks for it")
    checked, failed = 0, 0
    with tempfile.TemporaryDirectory(prefix="pv-") as tmp:
        tmp = pathlib.Path(tmp).resolve()
        sdk = tmp / "ext.go"
        sdk.write_text(text.replace(SERVE, SERVE + "\tfmt.Print(prog.Version)\n\tos.Exit(0)\n"), encoding="utf-8")
        for id in sys.argv[1:] or manifests.ids():
            manifest = manifests.load(id)
            if not programs(manifest):
                continue
            checked += 1
            with tempfile.TemporaryDirectory(dir=tmp) as own:
                wrong = [a for a in reported(id, manifest, sdk, pathlib.Path(own)) if a != VERSION]
            for answer in wrong:
                print(f"{id}: packaged as {VERSION}, the program says {answer!r}. "
                      "Read ext.Program's Version from the embedded persona-extension.json.", file=sys.stderr)
            failed += bool(wrong)
    print(f"program versions: {checked} Go extensions checked, {failed} wrong")
    return failed > 0


if __name__ == "__main__":
    sys.exit(main())
