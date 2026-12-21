"""Select the server module's Go toolchain, and the server packages to copy, for isolated migration fixtures."""
import json
import os
from pathlib import Path
import subprocess

SERVER_MODULE = "github.com/nwverse/persona/server"


def fixture_toolchain(bootstrap, server, isolated_environment):
    # Discover only the existing module cache, with user Go configuration disabled.
    cache_environment = {key: os.environ[key] for key in ('PATH', 'HOME', 'GOPATH', 'GOMODCACHE')
                         if key in os.environ}
    cache_environment.update(GOENV='off', GOTOOLCHAIN='local', GOWORK='off')
    cache = subprocess.run([bootstrap, 'env', 'GOMODCACHE'], env=cache_environment,
                           capture_output=True, text=True, check=True, timeout=30).stdout.strip()
    if not cache or not Path(cache).is_absolute():
        raise ValueError('Go returned an invalid module cache')
    # Let Go interpret both go and toolchain directives, including future versions.
    # Selection shares only the compiler cache; the fixture HOME remains isolated.
    environment = dict(isolated_environment, GOMODCACHE=cache, GOTOOLCHAIN='auto',
                       GO111MODULE='on', GOWORK='off')
    result = subprocess.run([bootstrap, 'env', '-json', 'GOROOT'], cwd=server, env=environment,
                            capture_output=True, text=True, check=True, timeout=120)
    root = json.loads(result.stdout)['GOROOT']
    if not isinstance(root, str) or not root or not Path(root).is_absolute():
        raise ValueError('Go returned an invalid toolchain root')
    go = Path(root) / 'bin' / ('go.exe' if os.name == 'nt' else 'go')
    # Read the module directives through Go's parser without editing the source module.
    result = subprocess.run([str(go), 'mod', 'edit', '-json'], cwd=server,
                            env=dict(environment, GOTOOLCHAIN='local'),
                            capture_output=True, text=True, check=True, timeout=30)
    module = json.loads(result.stdout)
    version = module['Go']
    if not isinstance(version, str) or not version:
        raise ValueError('server module has no Go version')
    directives = f'go {version}\n'
    if module.get('Toolchain'):
        directives += f'toolchain {module["Toolchain"]}\n'
    return str(go), directives


def _go_tokens(text):
    """Yield (kind, value) tokens from Go source, skipping whitespace, comments, and rune literals."""
    i, n = 0, len(text)
    while i < n:
        c = text[i]
        if c in " \t\r\n":
            i += 1
        elif text.startswith("//", i):
            nl = text.find("\n", i + 2)
            i = n if nl < 0 else nl + 1
        elif text.startswith("/*", i):
            end = text.find("*/", i + 2)
            i = n if end < 0 else end + 2
        elif c == "`":
            end = text.find("`", i + 1)
            if end < 0:
                break
            yield ("string", text[i + 1:end].replace("\r", ""))
            i = end + 1
        elif c == '"':
            j = i + 1
            while j < n and text[j] != '"':
                j += 2 if text[j] == "\\" else 1
            if j >= n:
                break
            yield ("string", text[i + 1:j])
            i = j + 1
        elif c == "'":
            j = i + 1
            while j < n and text[j] != "'":
                j += 2 if text[j] == "\\" else 1
            i = n if j >= n else j + 1
        elif c.isalpha() or c == "_":
            j = i + 1
            while j < n and (text[j].isalnum() or text[j] == "_"):
                j += 1
            yield ("ident", text[i:j])
            i = j
        else:
            yield ("punct", c)
            i += 1


def _imports(text):
    """The import paths of a Go file's import declarations (block and single-line forms; comments and strings
    elsewhere are not read)."""
    tokens = list(_go_tokens(text))
    found = set()
    i, n = 0, len(tokens)
    while i < n:
        if tokens[i] != ("ident", "import"):
            i += 1
            continue
        i += 1
        if i >= n:
            break
        if tokens[i] == ("punct", "("):
            i += 1
            while i < n and tokens[i] != ("punct", ")"):
                if tokens[i][0] == "string":
                    found.add(tokens[i][1])
                i += 1
            i += 1
        else:
            if tokens[i][0] == "ident" or tokens[i] == ("punct", "."):
                i += 1
            if i < n and tokens[i][0] == "string":
                found.add(tokens[i][1])
                i += 1
    return found


def server_imports(server, files):
    """The server packages that files need, directly or through each other: directories relative to server/, sorted.

    A fixture that compiles copied server sources needs every package they reach; a fixed list falls behind when one of
    them gains an import (#10517, #15778, #18670, and proto's sessionhost import from #22775). Reads the non-test .go
    files of each package without evaluating build tags, so a package only one platform needs is included too.
    """
    server = Path(server)
    prefix = SERVER_MODULE + "/"
    todo = [path for file in files for path in _imports(Path(file).read_text(encoding="utf-8"))]
    seen = set()
    while todo:
        path = todo.pop()
        if not path.startswith(prefix):
            continue
        package = path[len(prefix):]
        if package in seen:
            continue
        directory = server / package
        if not directory.is_dir():
            raise ValueError(f"{path} is imported but {directory} is not a directory")
        seen.add(package)
        for source in sorted(directory.glob("*.go")):
            if not source.name.endswith("_test.go"):
                todo.extend(_imports(source.read_text(encoding="utf-8")))
    return sorted(seen)
