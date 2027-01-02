# Demo Recorder

[简体中文](README.zh-CN.md) · [日本語](README.ja.md)

Records a scripted web page walkthrough, at desktop or phone width, as a captioned video of up to three minutes. The `demo-recorder` skill and its program go to the assistant and to the Agents Persona starts on every computer.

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
| `demo-recorder record <script.json> [-o out.mp4] [--force] [--json]` | Record; also writes `.sheet.jpg` and `.report.json`. `--force` deletes the old files of that name before it starts |
| `demo-recorder check <script.json>` | Check the script and estimate the length |
| `demo-recorder doctor` | Check the browser, the encoder, the fonts and the disk |
| `demo-recorder setup [--font] [--yes]` | Download the pinned browser, or a Chinese font on Linux |
| `demo-recorder sample <dir>` | Write two sample scripts, desktop and phone, and their pages |

The script format is in [SKILL.md](skills/demo-recorder/SKILL.md). Messages are in Chinese; `--json` adds stable error codes. Exit codes: 2 script, 3 computer, 4 a step, 5 the finished video, 130 interrupted.

## How it works

1. It starts a headless browser with a temporary profile over a pipe, with no debugging port, and stores the frames of `Page.startScreencast`.
2. It then draws the frames, captions, cursor and keys on a canvas in the same browser, encodes them with WebCodecs (H.264, or VP9 when that is missing) and writes the MP4 or WebM file itself.
3. It plays the file back and compares one frame per step with what was drawn. Only a file that passes, of 10 MB or less, is kept.

## Phone width

`"size": "phone"` (390×844), or 360 to 480 by 640 to 932, lays the page out as Chrome on an Android phone does: touch input, `pointer: coarse`, two or three device pixels per CSS pixel. Taps and swipes are drawn as a dot. It is not Safari, nor a real device.

## Sandbox on Ubuntu

Ubuntu 23.10 and later keep programs without an AppArmor profile from using what the browser sandbox needs, so the downloaded browser does not start. Either add `--no-sandbox` for pages you wrote yourself, or have an administrator add a profile as the [Chromium documentation](https://chromium.googlesource.com/chromium/src/+/main/docs/security/apparmor-userns-restrictions.md) describes. We have not tried the profile.

## Privacy

- Documents load only from the addresses in `open` and `allow`. A script that names no outside site may also use every loopback address; one that does must name local addresses too, so that an outside page cannot embed a local page. Anything else stops the recording before the request is sent. Only pages and embedded pages are checked. Images, style sheets and data that scripts read are not, so an outside page may still show local content that way.
- The text on screen is checked for email addresses, tokens, phone numbers, ID numbers and internal addresses. Matches are listed masked, and addresses in reports and messages leave out the query. Text inside images, background images, canvases and videos is not read: look at the contact sheet.
- Nothing is uploaded. The profile and the frames are deleted at the end, also after a failure or Ctrl-C. What a killed run leaves is deleted at the next start.

## Development

```sh
go test -count=1 ./...                                    # browser tests are skipped without a browser
DEMO_RECORDER_REQUIRE_BROWSER=1 go test -count=1 ./...    # a missing browser is an error
```
