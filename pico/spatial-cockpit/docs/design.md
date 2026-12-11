# Persona Spatial Cockpit: one-page design

## 1. Problem

People who drive four to six coding Agents in parallel lose the most time not to slow models but to an Agent that
stopped on a risky confirmation (a DDL migration, deleting a cache) that nobody noticed; switching back to the desktop
half an hour later is how they find out. The cockpit puts the Agents around the person in PICO's 3D space: **hear the
direction → turn and look → pinch to decide → add an instruction by voice**, so no one has to poll windows.

## 2. Windows and 3D layout

| Container | PICO form | Default size / placement | Job |
| --- | --- | --- | --- |
| `Default` | `DefaultWindowContainer` (`Form.Planar`, glass) | 1280 × 760 dp, straight ahead | Overview grouped by project with progress and the "time saved" metric; Needs You `Subwindow` and bottom `Toolbar` |
| `agent_window` | `WindowContainer` (`Form.Planar`, one per `tag = agentId`) | 620 × 720 dp, free-floating around the main window | One Agent: conversation and tool stream, steps, its highlighted confirmation card, voice and quick commands |
| `orb_radar_volume` | `WindowContainer` (`Form.Volumetric`) | 920 × 540 × 920 dp, desk-sized | 3D status orbs: ECS-driven spheres, orbit rings and point lights, with name plates |
| `mr_command_stage` | `Stage` (mixed reality passthrough) | 1.4 m radius, −52° to +52° arc | Five orbs on an arc in front of the real desk with a compact HUD |

## 3. Input

- **Gaze lock**: `EyeTrackingProvider` (or the head ray from `HMDTrackingProvider` without eye tracking) measures the
  angle to each orb; within 17.5° the orb is focused and its ring highlights.
- **Gestures** (edge-triggered, release required, 700 ms cooldown):
  - **Allow**: right index pinch (≥ 0.80) while looking at a waiting Agent; a tap on the orb for low and medium risk.
  - **Decline**: left index pinch (≥ 0.80) or a two-hand twist of ≥ 18°; the Agent switches to its safe fallback.
  - **High risk**: a tap only focuses. Approval needs the Allow button, a voice command, or look + right pinch, because a
    stray tap is the easiest input to trigger by accident.
- **Voice**: Android `SpeechRecognizer` in the headset's language, delivered to the Agent being looked at. "Allow, but
  back up first" approves; a refusal or a negated approval ("don't allow" and its Chinese and Japanese equivalents)
  always declines.
- **Emulator**: a head-turn slider (−60° to +60°), pinch buttons and sample voice commands cover every flow; compatible
  with `pico-cli emulator input mode eye_hand`.

## 4. Spatial audio

- Each orb `Entity` has an `ObjectAudioComponent` (`DistanceAttenuationMode.INVERSE_SQUARED` with `Directivity`) and
  plays mono WAV cues: a two-tone pulse for "needs you" (880 → 1318 Hz), a major chord for allowed, a low double pulse
  for declined, a bell for done. The sound comes from the orb's azimuth.
- Without a 3D container open, an equal-power stereo pan by `sin(azimuth)` keeps the direction audible.

## 5. Data and configuration

- `AgentGateway` separates the UI from the source. `MockAgentGateway` runs three projects and five Agents offline and
  raises confirmations and alerts on a timer; its clock is injected so tests are deterministic.
- `HttpAgentGateway` is the Persona hub contract. It has no default address and never sends without a validated
  address (`HubEndpointConfig`), a token from `HubCredentials` and a transport.
- Text from the domain and data layers is `UiText` (a key and arguments), resolved from `strings_cockpit.xml` in
  English, Simplified Chinese and Japanese.

## 6. Stack

Kotlin 2.4.21 with Compose, PICO Spatial SDK BOM 6.3.4 (`core`, `foundation`, `ui:{platform,foundation,design}`,
`tracking`, `sense`), AGP 9.5.0, Gradle 9.8.2, `compileSdk`/`targetSdk`/`minSdk` 35, arm64-v8a with 16 KB page
alignment, debugged with `@picoxr/pico-cli`.
