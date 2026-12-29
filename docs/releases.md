# Extension releases

## Compatible releases

The version you see in the Extension Market depends on the Persona server's build and platform.
The server picks the newest compatible release with a package for that platform. If a newer release
requires a newer server, you may still be able to install an earlier version.

If installation is unavailable, check whether the extension needs a different server build or lacks a package for your platform.
For an installed extension, see [when automatic updates run](extensions/extensions.md#auto-upgrade).

When publishing, keep the top-level package compatible with older servers that ignore the `releases` list.
See the [marketplace format and selection rules](extensions/extensions.md#extension-marketplace)
and the [distribution workflow](../extensions/README.md#ci-catalog--distribution).
