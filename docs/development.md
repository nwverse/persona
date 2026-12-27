# Develop an extension

Start with the [capability map](extensions/capability-map.md) to choose how the extension connects to Persona.
Keep the manifest and dependencies together under `extensions/<id>/`.
Use the [repository commands](../extensions/README.md#common-commands) to scaffold a Go extension, check its manifest and build a package.

## Add a Python extension

Use [the larkx manifest](../extensions/larkx/persona-extension.json) and [its launcher](../extensions/larkx/bin/larkx) as a working example.
Point `runtime.command` at the executable launcher. Put `requirements.txt` beside the manifest so the
[extension checks](../scripts/extensions/ci.sh) discover the Python tests.

Run the same tests from the extension's directory with `python3 -I -B -m unittest discover -s tests`.
They run before the extension installs its runtime dependencies. For a live check, follow the
[local development guide](extensions/capability-map.md#build-and-local-mount-loop).
