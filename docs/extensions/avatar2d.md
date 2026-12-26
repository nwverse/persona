# Check listening motions during a voice call

Listening reactions are optional and off by default in the [Voice settings](../../extensions/voice/persona-extension.json).
They open an extra session billed by connection time. Check the cost before enabling them.

## Listening motions (listen.v1)

The avatar must be visible and the call must use a model listed for silent listening.
Even then, the [motion filter](../../extensions/avatar2d/internal/listen/listen.go)
suppresses repeats and can skip reactions for a quieter character. It uses only expressions that
the pack supports. If a particular reaction never appears, check the [character pack](../../extensions/avatar2d/README.md#pack-importer).
