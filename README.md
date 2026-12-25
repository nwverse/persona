<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/banner-dark.svg">
  <img src="docs/assets/readme/banner-light.svg" alt="Persona: your SuperAgent. One place for every task." width="100%">
</picture>

English · [简体中文](README.zh-CN.md)

**Persona is an AI assistant you run on your own computer.** Ask what needs your attention today, review a draft or approve a plan from your phone.

[Try the demo](#get-started) · [Install Persona](docs/operations/getting-started.md) · [Video tour](#video-tour) · [Extensions](#extensions) · [Docs](docs/README.md)

</div>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/hero-dark.webp">
  <img src="docs/assets/readme/hero-light.webp" alt="Persona on iPhone showing the Inbox, a plan awaiting approval, Assistant, work in progress and connected computers" width="100%">
</picture>

<p align="center"><sub>Demo mode with sample data.</sub></p>

<p align="center">
<a href="#video-tour"><img src="docs/assets/promo-preview-en.webp" alt="Preview the Persona video tour" width="48%"></a>
<a href="https://github.com/nwverse/persona-extensions#video-tour"><img src="https://raw.githubusercontent.com/nwverse/persona-extensions/main/docs/assets/promo-preview.webp" alt="Persona Extensions: add the market with one line, then pick the extensions you need" width="48%"></a>
</p>

## Video tour

https://github.com/user-attachments/assets/1c16db32-72e3-4d74-8cbf-1976d27b0b78

[HD video and subtitles](https://github.com/nwverse/persona/releases/tag/promo-v1) · Some screens show an earlier version.

## Features

- **[Assistant](docs/assistant/assistant.md)** can plan a trip or draft a reply.
- **[Inbox](docs/assistant/inbox.md)** brings messages and requests for approval together.
- **[Knowledge](docs/assistant/knowledge.md)** gives your assistant context from past conversations.
- **[Phone tools](docs/apple/phone-tools.md)** let you check your calendar and approve changes on your phone.
- **[Siri and Shortcuts](docs/apple/siri.md)** let you ask by voice.
- **[Live Activities](docs/apple/live-activity.md)** show progress on your Lock Screen.
- **[Chat apps](docs/extensions/channels.md)** like WeChat can connect to Persona through extensions.
- **[The Agents view](docs/integrations/runtimes.md)** lets you follow Claude Code and Codex sessions and answer questions from your phone.

## Get started

- **Try it on iPhone.** Install the [TestFlight beta](https://testflight.apple.com/join/vsjfy3hE) and tap **Explore demo** on the pairing screen. Replies are simulated. No server required.
- **Host Persona.** Run the [installer](https://personaside.com/#start) on an always-on computer. Follow the [setup guide](docs/operations/getting-started.md) to pair your phone by QR code, connect a computer and choose a model.
- **Source builds and Docker.** [Configuration](docs/operations/config.md) · [Deployment](docs/server/server.md) · [Docker](docs/operations/docker.md) · [Build for HarmonyOS 7](harmony/README.md)

## How it works

Your devices connect to your own Persona server (the hub), which stores your chats. Agents run on your computers. Keep pairing codes private and read the [network and security guide](docs/operations/network.md) before enabling remote access.

## Extensions

Open **Settings → Extensions → Extension Market** to install tools from [Persona Extensions](https://github.com/nwverse/persona-extensions). If the official market is missing, add `github:nwverse/persona-extensions`.

[Connect data sources](docs/extensions/connectors.md) · [Extension source](extensions/README.md) · [Build an extension](docs/extensions/extensions.md)

## Docs

[All guides](docs/README.md#docs-index) · [Architecture](docs/server/architecture.md) · [Protocol](docs/protocol/protocol.md) · [Contributing](CONTRIBUTING.md) · [Agent guide](CLAUDE.md)

<details>
<summary>Clients, Agents and engines</summary>

[![client: iPhone](docs/assets/readme/badge-iphone.svg)](docs/apple/ios.md) [![client: iPad](docs/assets/readme/badge-ipad.svg)](docs/apple/ios.md) [![client: Web](docs/assets/readme/badge-web.svg)](docs/web/web.md) [![client: Android](docs/assets/readme/badge-android.svg)](docs/android/android.md) [![client: Apple Watch](docs/assets/readme/badge-apple-watch.svg)](docs/apple/ios.md) [![client: Vision Pro](docs/assets/readme/badge-vision-pro.svg)](docs/apple/vision.md) [![client: Mac](docs/assets/readme/badge-mac.svg)](docs/desktop/desktop.md) [![client: CarPlay voice](docs/assets/readme/badge-carplay.svg)](docs/apple/carplay.md)<br>
[![agent: Claude Code](docs/assets/readme/badge-claude-code.svg)](docs/integrations/claude-integration.md) [![agent: Codex](docs/assets/readme/badge-codex.svg)](docs/integrations/codex.md) [![agent: opencode](docs/assets/readme/badge-opencode.svg)](docs/integrations/opencode.md) [![agent: pi](docs/assets/readme/badge-pi.svg)](docs/integrations/pi.md) [![agent: DSH](docs/assets/readme/badge-dsh.svg)](docs/integrations/dsh.md) [![agent: Antigravity CLI](docs/assets/readme/badge-antigravity.svg)](docs/integrations/runtimes.md#antigravity-cli)<br>
[![engine: herdr](docs/assets/readme/badge-herdr.svg)](docs/integrations/engines.md) [![engine: Orca](docs/assets/readme/badge-orca.svg)](docs/integrations/engines.md) [![engine: Herdr App](docs/assets/readme/badge-herdr-app.svg)](docs/integrations/engines.md) [![engine: Paseo](docs/assets/readme/badge-paseo.svg)](docs/integrations/paseo.md) [![engine: Cindy](docs/assets/readme/badge-cindy.svg)](docs/integrations/engines.md)

[HarmonyOS](docs/harmony/harmony.md) · [CarPlay setup](docs/apple/carplay.md#enabling-it) · [Agent runtimes](docs/integrations/runtimes.md) · [Engine capabilities](docs/integrations/engines.md#capabilities-by-engine)

</details>

<a name="star-history"></a>
<details>
<summary>Star History</summary>

<a href="https://www.star-history.com/#nwverse/persona&Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=nwverse/persona&type=Date&theme=dark" />
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=nwverse/persona&type=Date" />
    <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=nwverse/persona&type=Date" />
  </picture>
</a>

</details>

## License

[MIT License](LICENSE) · [Third-party notices](THIRD_PARTY_NOTICES.md)
