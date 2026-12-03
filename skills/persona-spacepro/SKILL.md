---
name: persona-spacepro
description: Build, deploy, and zero-friction auto-pair Persona on PICO Space Pro (PICO OS 6) with live Mac Persona Hub sync, real AudioRecord Voice Orb, and full-parity embedded Hub views.
---

# Persona on PICO Space Pro (PICO OS 6)

Use this skill whenever building, installing, auto-pairing, or verifying Persona's native Spatial Compose client (`android/spacepro`) on a PICO Space Pro headset.

## Architecture Summary

- **Zero-Friction Auto-Pairing**: `LaunchActivity` accepts local loopback `persona://pair?...` deep links (`127.0.0.1:18660` / `18662`) or explicit `persona.spacepro.EXTRA_AUTO_PAIR=true` provisioning intents, silently redeems the short-lived `jp_` code for a durable `jd_` device token, encrypts it into AndroidKeyStore AES-256-GCM (`SecureHubStore`), scrubs the intent payload, and lands directly on the live Assistant workspace with zero manual taps or typing.
- **Cold-Start Local Mac Hub Probe**: When unpaired on cold start, `SpatialAppController` automatically probes `http://127.0.0.1:18660/api/v1/health` so Space Pro presents a calm 1-tap "Local Mac Hub Detected" state instead of an empty form.
- **Remote Hub Parity**: Manual QR scanning (`QrPairingScanActivity`), pasted pairing links, and OPAQUE RFC 7636 PKCE browser password login (`SpaceProPasswordLogin` with `persona://password-login` callback) remain intact for remote hubs.
- **Real Audio-Reactive Voice Orb**: `SpaceProVoiceEngine` uses real Android `AudioRecord` (16 kHz mono PCM_16BIT, `VOICE_COMMUNICATION`, hardware `AcousticEchoCanceler`) with runtime `RECORD_AUDIO` permission handling, live normalized RMS + 16-band waveform, and `SpeechRecognizer` dictation into the active Assistant conversation.
- **Full 1:1 Main-Branch Hub Parity**: Native Spatial Compose Assistant & Agents views (with `Machine -> Repo -> Worktree -> Session` grouping, approvals, live VT terminal, detached Agent & Remote Screen windows, and interrupt control) plus live Inbox/Todos/Directions/Token Usage/Extensions/Remote Files APIs and authenticated `#token=` WebView handoff to the paired Hub (`http://127.0.0.1:18660/` over loopback, or pinned HTTPS for remote hubs).

## Standard Deploy & Auto-Pair Workflow

1. **Run unit tests and assemble the Space Pro APK**:
   ```bash
   cd android
   ./gradlew :spacepro:testDebugUnitTest :spacepro:assembleDebug --console=plain
   ```
   Verify the APK is produced at `android/spacepro/build/outputs/apk/debug/spacepro-debug.apk` (arm64-v8a, 16 KB ELF page aligned).

2. **Install onto PICO Space Pro** (wireless `127.0.0.1:15555` preferred, or USB serial):
   ```bash
   adb -s 127.0.0.1:15555 install -r android/spacepro/build/outputs/apk/debug/spacepro-debug.apk
   ```

3. **Zero-friction auto-pair to the live local Mac Persona Hub**:
   ```bash
   scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555
   ```
   What this script does automatically:
   - Verifies `http://127.0.0.1:18660/api/v1/health` is healthy on the Mac.
   - Binds `adb reverse tcp:18660 tcp:18660` and `adb reverse tcp:18662 tcp:18662`.
   - Runs `~/.persona/bin/persona-hub pair --android` silently in-process (never echoing secrets).
   - Rewrites the pairing URI endpoint to `http://127.0.0.1:18660` with `tls=18662` + SPKI fingerprint pin `fp`.
   - Fires `adb shell am start` with `persona.spacepro.EXTRA_AUTO_PAIR=true` to `persona.spacepro.platform.LaunchActivity` and redacts all intent output.

4. **Dry-run health & tunnel check** (no token minted):
   ```bash
   scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555 --dry-run
   ```

## Hard Security & Hygiene Rules

- **NEVER** print, log, echo, commit, or paste `persona-hub pair` output, `jp_` pairing tokens, `jd_` device tokens, `am start` `dat=` lines, `~/.persona/` secrets, or company hostnames/IPs.
- **NEVER** use `rm -rf`.
- When testing pairing in automated scripts or CI, inspect only redacted schema metadata (e.g. parameter keys, ports, prefix lengths) — never raw token values.
- For remote non-loopback hubs without ADB, guide the user to use Headset QR Scan, Paste Pairing Link, or OPAQUE Password Sign-In inside Connection Settings.
