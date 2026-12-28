# Find the source of an avatar

Choose a look in **Settings → Avatar**. A look can change the colors and status indicator
as well as the picture. To identify a look supplied by Custom Looks, find its name under
`contributes.looks` in the [package manifest](../../extensions/custom-looks/persona-extension.json).
Each entry pairs its ID with the image files for different sizes.

The package contains artwork and declarations only. If the look is missing, check that the
extension is enabled and review [how Persona loads avatars](extensions.md#avatars-looks-3200).
