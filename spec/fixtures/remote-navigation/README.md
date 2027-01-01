# Six-key navigation

`cases.json` says where the focus goes when up, down, left, right, confirm or back is pressed, so that every client moves the
same way. `web/src/lib/remote-nav-model.ts` is the reference implementation and `remote-nav-model.test.ts` reads every case.

- `layouts`: named screens. A layout has `layers` (the page, then what lies over it; the last one takes the keys), a layer
  has `zones`, a zone has `stops`. Boxes are `[x, y, width, height]` in one coordinate space.
- `steps`: `layout` + `state` + `key` give `expect`: the `effect` and what must hold of the new state. A field that `expect`
  leaves out is not checked.
- `presses`: which of a series of key events count as a press (long presses, bounces, lost key-ups, one press reported twice: `by` is where it came from).
- `repairs`: where the focus goes when its stop disappeared from `last`.

Change a rule here first, then in each client. Key codes are not part of it: each client tests its own mapping.
