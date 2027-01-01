# Demo Recorder

[简体中文](README.zh-CN.md) · [日本語](README.ja.md)

Records a scripted web page walkthrough as a captioned video of 60 to 120 seconds. The `demo-recorder` skill and its program go to the assistant and to the Agents Persona starts on every computer.

| Extension point | Contribution | Behavior |
| --- | --- | --- |
| `skills` | `demo-recorder` | The skill (`skills/demo-recorder/SKILL.md`) and its program, one build per platform; `agents: true`. |

## Requirements

- macOS on Apple silicon, or Linux on amd64 or arm64.
- A Chromium-family browser. It looks for one from `setup`, then Playwright, then the system. Without one, `demo-recorder setup` says what it would download (Chrome for Testing, 106 to 132 MB, at most 294 MB on disk) and `--yes` downloads it. ffmpeg, Node and administrator rights are not needed, except for the browser's own system libraries on a minimal Linux.
- Agents on other computers get the skill only when this package comes from the official marketplace, or under `personad extension dev`.

## Commands

| Command | What it does |
| --- | --- |
| `demo-recorder record <script.json> [-o out.mp4] [--force] [--json]` | Record; also writes `.sheet.jpg` and `.report.json` |
| `demo-recorder check <script.json>` | Check the script and estimate the length |
| `demo-recorder doctor` | Check the browser, the encoder, the fonts and the disk |
| `demo-recorder setup [--font] [--yes]` | Download the pinned browser, or a Chinese font on Linux |
| `demo-recorder sample <dir>` | Write a sample script and page |

The script format is in [SKILL.md](skills/demo-recorder/SKILL.md). Messages are in Chinese; `--json` adds stable error codes. Exit codes: 2 script, 3 computer, 4 a step, 5 the finished video, 130 interrupted.

## How it works

1. It starts a headless browser with a temporary profile over a pipe, with no debugging port, and stores the frames of `Page.startScreencast`.
2. It then draws the frames, captions, cursor and keys on a canvas in the same browser, encodes them with WebCodecs (H.264, or VP9 when that is missing) and writes the MP4 or WebM file itself.
3. It plays the file back and compares one frame per step with what was drawn. Only a file that passes, of 10 MB or less, is kept.

## Privacy

- Documents load only from loopback addresses, the sites in `open` and those in `allow`. Anything else stops the recording before the request is sent. Images, scripts and other resources of an allowed page are not restricted.
- The text on screen is checked for email addresses, tokens, phone numbers, ID numbers and internal addresses. Matches are listed masked. Text inside images, canvases and videos is not read: look at the contact sheet.
- Nothing is uploaded. The profile and the frames are deleted at the end, also after a failure or Ctrl-C.

## Development

```sh
go test -count=1 ./...                                    # browser tests are skipped without a browser
DEMO_RECORDER_REQUIRE_BROWSER=1 go test -count=1 ./...    # a missing browser is an error
```
