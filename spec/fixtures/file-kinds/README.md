# file-kinds

Which kind of file a name says it is, for its icon and color on the web and the iPhone (#39885).

- `kinds.json`, `kinds`: each kind with its extensions (lower case, each in one kind) and the named color of its icon;
  `null` leaves the icon the color of its place.
- `other`: names that get the plain file icon. An unknown extension is never drawn as code, and `.key` is a Keynote deck or
  a private key.

Checked by `web/src/views/session/files/file-kinds.test.ts`, `apple/PersonaTests/FileGlyphTests.swift` and the
[shared Rust core](../../../native/app-core/README.md) with C11, host JNI and ArkTS replays (#52423). Each client
picks its own symbols and shades. Add an extension to this list and all three tables. Only the last dot of the
filename starts an extension, and never a leading dot alone. A path ending in `/` names a folder, not a file kind.
