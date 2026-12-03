# Persona on PICO Space Pro (PICO OS 6) · PICO Space Pro 原生空间客户端

[中文指南](#中文指南) · [English Guide](#english-guide) · [Architecture](#spatial-architecture)

Persona brings your self-hosted personal SuperAgent and live Mac coding agents (**Claude Code**, **Codex**, **Antigravity**, **Herdr**, **Orca**) into **PICO Space Pro (PICO OS 6 / Android 16 / B3110)** through two coordinated tracks connected to the same Persona Hub ([`docs/protocol/protocol.md`](../protocol/protocol.md)) and governed by the same product rules ([`docs/SUPER_RULES.md`](../SUPER_RULES.md)):

1. **Native Spatial Compose Client (`android/spacepro`)**: Kotlin + Jetpack Spatial Compose (PICO Spatial BOM `6.3.4`), `compileSdk = 35` / `minSdk = 35` / `targetSdk = 35`, `arm64-v8a`, 16 KB ELF page alignment (`0x4000`), 3-layer 1024 × 1024 3D launcher icon (`PXRC-Package-R1001`), and official `pico-release-cli` publishing metadata (`android/spacepro/vibelab.yaml`).
2. **WebSpatial React 2.0 Track (`web/`)**: Progressive spatial upgrade powered by `@webspatial/react-sdk@2.0.0` and `@webspatial/core-sdk@2.0.0` for PICO OS 6 Chromium M138 (`WebRouterActivity`), with zero static SDK cost on standard 2D browsers.

## Spatial Architecture

```mermaid
flowchart LR
    subgraph Mac["Mac Host · Persona Hub"]
        Hub["persona-hub (:18660 HTTP / :18662 TLS)"]
        Agents["Live Runtimes: Claude Code · Codex · Antigravity · Herdr · Orca"]
        PairCli["scripts/spacepro-auto-pair.sh (persona-hub pair --android)"]
        Agents <--> Hub
        PairCli --> Hub
    end

    subgraph Transport["Encrypted & Loopback Transport"]
        Adb["adb reverse tcp:18660 / tcp:18662 (127.0.0.1 loopback)"]
        Remote["Remote HTTPS + SPKI Pin / OPAQUE PKCE / Macro QR"]
    end

    subgraph Headset["PICO Space Pro · PICO OS 6 Shared Space"]
        Main["persona_main_window (1280x780dp Cloud Crystal Cockpit)"]
        Ornament["VisionNeedsYouOrnament (Floating Bottom Glass Pill)"]
        Sub["Right Subwindow (360dp Terminal · Chat · Approvals)"]
        Detached["persona_agent_window (960x680dp Detached Agent Windows)"]
        Screen["persona_remote_screen_window (1120x700dp Remote Screen)"]
        Orb["persona_voice_orb_window (540x520x360dp 3D Voice Orb)"]
        Main --- Ornament
        Main --- Sub
        Main --> Detached
        Main --> Screen
        Main --> Orb
    end

    Hub <--> Adb
    Hub <--> Remote
    Adb <--> Main
    Remote <--> Main
    PairCli -. "EXTRA_AUTO_PAIR=true (loopback only)" .-> Main
```

---

<a id="中文指南"></a>
## 中文指南

### 1. 零摩擦 `persona-hub pair --android` 自动配对与连接路径

Space Pro 客户端以真实 Mac Hub 同步为第一入口，首次打开不再展示冗长表单或推销演示模式：

1. **冷启动本地环回自动探测（`LocalHubProbeState`）**
   - 未配对时，`SpatialAppController.bootstrap()` 自动探测 `http://127.0.0.1:18660/api/v1/health`。
   - 探测到运行中的 Mac Persona Hub 后，主界面直接呈现克制的云晶玻璃卡片 **「已发现 Mac Hub / 一键连接 Mac Hub」**；若已存在加密凭据则立即恢复长连接。
2. **一条命令完成零摩擦无线自动配对（`scripts/spacepro-auto-pair.sh`）**
   - 自动确认本机 Mac Hub 健康状态（`http://127.0.0.1:18660/api/v1/health`）并检测本机 Agent 运行时（`claude`、`codex`、`agy`、`herdr`、`orca`）。
   - 自动通过无线 ADB（默认优先 `127.0.0.1:15555`）或 USB 绑定双向环回端口 `adb reverse tcp:18660 tcp:18660` 与 `adb reverse tcp:18662 tcp:18662`。
   - 在进程内静默调用 `persona-hub pair --android` 签发短时 `jp_` 配对码，通过环回重写将主地址指向 `http://127.0.0.1:18660`（携带 `tls=18662` 与 SPKI 指纹 `fp`），并向 `persona.spacepro.platform.LaunchActivity` 发送携带 `persona.spacepro.EXTRA_AUTO_PAIR=true` 的 Intent。
   - 头显端静默将短时 `jp_` 兑换为持久 `jd_` 设备令牌，写入 AndroidKeyStore AES-256-GCM 加密存储（`SecureHubStore`），立即清空 Intent 中的敏感载荷，直接进入实时 **助手** 工作台。

```bash
# 仅做健康检查、Agent 运行时识别与 adb reverse 隧道校验（不生成任何令牌）
scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555 --dry-run

# 零摩擦自动配对（全程在进程内完成，绝不回显令牌、指纹或 dat= 链接）
scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555
```

3. **安全边界与远端连接方式**
   - **严格环回静默配对门禁（`PairingInputParser.isSilentAutoPairAllowed`）**：即使外部应用通过 `BROWSABLE` Deep Link 传入 `EXTRA_AUTO_PAIR=true`，仅严格本地环回地址（`127.0.0.1`、`localhost`、`[::1]`、`[::ffff:127.0.0.1]`）允许静默配对（默认仅限 `18660` / `18662` 端口；自定义环回端口须同时携带 `EXTRA_AUTO_PAIR=true`）。任何局域网或公网 Hub 地址都会强制走用户替换确认，杜绝恶意链接静默劫持 Hub。
   - **日志与字符串脱敏**：`ParsedPairingInput.toString()`、`SecureHubStore.StoredHub.toString()`、`HubWebAccess.toString()`、`RemoteScreenTarget.toString()` 均隐藏令牌；`scripts/spacepro-auto-pair.sh` 失败输出强制过滤 `persona://pair`、`token=`、`fp=`、`dat=`、`hub=`、`jp_`、`jd_`。
   - **远端 HTTPS Hub 完整支持**：
     - **OPAQUE RFC 7636 PKCE 浏览器密码登录（`SpaceProPasswordLogin`）**：校验严格 HTTPS 地址 -> `GET /api/v1/auth/password/state` -> `/login/device` -> `persona://password-login` 回调 -> `POST /api/v1/auth/password/exchange`。
     - **头显相机微距扫码（`QrPairingScanActivity`）**：调用 Space Pro 头显微距自动对焦相机与 ZXing 解码，并支持拉起 PICO 系统扫码中心或手动粘贴配对链接。

### 2. Mac 端 Claude Code / Codex / Antigravity 实时会话同步与完整主分支能力

配对完成后，Space Pro 自动同步 Mac Persona Hub 的全部实时状态与主分支工作台能力：

- **分层实时 Agent 树（`AgentsPane` / `MachineAgentTree`）**
  - 按 **电脑 -> 仓库（Repo）-> Worktree（分支）-> 实时会话** 自动归组 Mac 上运行的 **Claude Code**、**Codex**、**Antigravity（`agy`）**、**Herdr** 与 **Orca** 会话。
  - 按优先级排序（`需要你 NeedsYou` -> `工作中 Working` -> 最近活跃），配语义呼吸状态点。
  - 每条会话提供单次捏合直达操作：**批准 / 允许 / 拒绝**（危险操作间距 `>= 24 dp`）、**回复**、**中断（`interruptSession`）**、**侧窗查看（`Subwindow`）** 与 **独立新窗弹出（`DetachedAgentWindow`）**；每台在线电脑标题栏提供一键 **远程屏幕**。
- **零空态一键新建会话（`+ 新建会话`）**
  - 当 Mac 上尚未运行会话（或需要新增任务）时，顶部与空态栏均提供克制的 **`+ 新建会话`** 入口，支持一键在当前筛选或首台在线 Mac 上启动 **Claude Code**（`claude`）、**Codex**（`codex`）或 **Antigravity**（`agy`）。
  - 控制器通过 `SpatialAppController.startQuickAgentSession(machineId, agent, cwd)` 调用 `HttpAgentCreationService`（`GET /api/v1/machines/<id>/launchers`、`/dirs`、`POST /api/v1/sessions`），创建成功后自动在右侧 `Subwindow` 中打开该会话。
- **1:1 主分支完整工作台（`HubParityWebPane` + 原生 Kotlin Hub API）**
  - 侧边栏工作台区内置 **收件箱（`/inbox`）**、**待办与日程（`/todos`）**、**知识库（`/kb`）**、**用量日历（`/overview` + 原生今日 / 7 天 / 30 天用量条）**、**电脑与文件（`/machines`）**、**扩展市场（`/settings?tab=extensions`）**，设置内提供 **完整 Hub 设置（`/settings`）**。
  - 原生接入 `HttpInboxAssistantTransport`、`HttpTasksApi`、`HttpAssistantManagement`、`HttpExtensionManagement`、`HttpMachineManagement` 与 `HubSessionFiles` 驱动侧栏计数徽标。
  - WebView 认证仅通过 URL Fragment `#token=` 传递（与 `web/src/lib/auth.ts` 的 `takeToken()` 对齐，不落 HTTP 路径或查询串）；本地环回优先走 `http://127.0.0.1:18660` 保证内置 `ws://` WebSocket 畅通，远端 HTTPS Hub 强制执行 SPKI 指纹预检（`RfbProtocol.verifyPinnedHubTls`）与同源锁（`RfbProtocol.isSameHubOrigin`）。

### 3. Vision Pro 壳层对齐（`docs/apple/vision.md`）与 Space Pro 硬件增强

`:spacepro` 严格遵循 Persona 的 [`docs/SUPER_RULES.md`](../SUPER_RULES.md) 与 [`docs/apple/vision.md`](../apple/vision.md) 空间壳层设计，并在 PICO OS 6 硬件能力开放处提供更进一步的空间体验：

| 空间能力 | Apple Vision Pro（`docs/apple/vision.md`） | PICO Space Pro（`android/spacepro`） |
| --- | --- | --- |
| 主导航壳层（Super Rule 3） | 左侧纵向系统 `TabView` 装饰栏，仅保留「助手」与「Agents」两项主入口及各自未处理徽标 | 左侧视点跟随空间 `TabBar`（`MainCockpitWindow`），仅保留 **助手** 与 **Agents**（分别绑定 `assistantNeedsYouCount` / `agentNeedsYouCount` 的 `NumberBadge`）；次级工作台与设置收于 308 dp 云晶玻璃侧栏 |
| 底部「Needs You」玻璃胶囊 | `.ornament(attachmentAnchor: .scene(.bottom))` 合并两标签角标总数，点击 **Go** 跳转等待最久项，为 0 时隐藏 | **`VisionNeedsYouOrnament`**：云晶玻璃底部悬浮装饰条，实时显示 `assistantNeedsYouCount + agentNeedsYouCount`（自动过滤镜像卡与上级托管卡），轻捏 **前往 →** 直达等待最久项或依次轮询，采用 `Spring.DampingRatioNoBouncy` 动效，数量为 `0` 时完全卸载 |
| 独立多 Agent 窗口 | `WindowGroup("对话", id: "chat", for: SessionKey.self)` 独立会话窗口 | **`persona_agent_window`**（`Form.Planar`，960 × 680 dp，`DetachedAgentWindow`）：左侧对话与审批卡 + 右侧实时 VT 终端（`ScrollbackGrid`），内置一键 **中断** 与独立窗口多语言包装 |
| 伴随检查侧窗 | 窗口内页面栈推送 | 右侧原生 **`Subwindow`**（`SubwindowPlacement.Right`，360 dp）：不离开主驾驶舱即可切换查看实时终端、对话与待审批卡片 |
| 3D 音频响应语音球 | 共享 iOS `AVAudioSession` 通话音频，无独立体素语音球 | **`persona_voice_orb_window`**（`Form.Volumetric`，540 × 520 × 360 dp，`VoiceOrbVolumeWindow`）：Z 分层 `Box3D` + PICO 硬件 `SpatialView` 3D 球核 + 真实 16 kHz PCM `AudioRecord` RMS 驱动的多环阻尼光晕与 16 频段波形、硬件 `AcousticEchoCanceler` + `NoiseSuppressor`、API 35 `SpeechRecognizer` 实时转写条及一键 **发送 / 聆听 / 中断** |
| 远程屏幕悬浮窗 | 不支持 VNC 画中画 | **`persona_remote_screen_window`**（`Form.Planar`，1120 × 700 dp，`RemoteScreenWindow`）：独立空间悬浮屏，支持 SPKI 钉扎 Hub `/screen/<machine>` 与直连 RFB/VNC，支持仅观看 / 接管操控切换 |
| 头显扫码配对 | 不向第三方应用开放摄像头，仅能粘贴链接 | **`QrPairingScanActivity`**：直接调用头显微距自动对焦摄像头扫码配对，并可联动 PICO 系统扫码中心 |
| 6DoF 手柄返回与触觉 | visionOS 无手柄触觉 | 开启 `android:enableOnBackInvokedCallback="true"`，`LaunchActivity` 将返回键 / Y / B 映射至 `SpatialAppController.handleBackNavigation()`（按 **侧窗 -> 设置 -> 嵌入页 -> 退至后台** 逐层收起）；仅在显式 **批准** 与 **语音发送** 触发 `rememberSpatialConfirmHaptic()`，绝无悬停误震 |
| 空间人机工学（Cloud Crystal） | visionOS 系统玻璃与 `VisionTokens` | 单层云晶玻璃、同心圆角（`28 dp - 12 dp = 16 dp`）、`>= 60 dp` 眼动捏合热区（`SpatialTokens.HitMin`）、`>= 16 dp` 常规间距、`>= 24 dp` 危险操作隔离、`>= 17 sp` 正文字号、默认折叠工具调用行（Super Rule 2）、发送即刻 `处理中` 乐观反馈（Super Rule 5） |

### 4. AI Agent Skill 使用方式（`skills/persona-spacepro/SKILL.md`）

仓库内置专用 Agent Skill [`skills/persona-spacepro/SKILL.md`](../../skills/persona-spacepro/SKILL.md)，任何支持 Skill 的 AI 编码助手（Claude Code、Codex、Antigravity 等）均可一键完成 Space Pro 的编译、单测、安装与自动配对：

- **触发方式**：在仓库内向你的 AI Agent 说明「使用 `persona-spacepro` skill 编译安装并自动配对 Persona 到 PICO Space Pro」。
- **标准自动化流水线**：
  1. 运行单元测试并打包 Debug APK：
     ```bash
     cd android
     ./gradlew :spacepro:testDebugUnitTest :spacepro:assembleDebug --console=plain
     ```
  2. 无线安装到 PICO Space Pro（优先 `127.0.0.1:15555`，也可指定 USB 序列号）：
     ```bash
     adb -s 127.0.0.1:15555 install -r android/spacepro/build/outputs/apk/debug/spacepro-debug.apk
     ```
  3. 验证隧道并执行零摩擦自动配对：
     ```bash
     scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555 --dry-run
     scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555
     ```
- **Agent 硬性安全守则**：严禁打印、记录、回显或提交 `persona-hub pair` 原始输出、`jp_` / `jd_` 令牌、`am start` `dat=` 载荷、`~/.persona/` 凭据或私人主机名/内网 IP；严禁执行 `rm -rf`。

### 5. 本地化、3 层空间图标、验证与发布

- **三语同步（`zh-Hans` / `en` / `ja`）**：`android/spacepro/src/main/res/values-zh/strings.xml`、`values/strings.xml`、`values-ja/strings.xml` 由 `scripts/app/android_i18n_check.py` 与 `SpaceProV2FlowsTest` 双重守卫键集合与占位符 1:1 一致性；所有独立窗口均通过 `SpatialLocale.wrapContext` 同步当前语言。
- **3 层 3D 启动图标（`PXRC-Package-R1001`）**：`android/spacepro/src/main/res/values/drawables_3d.xml` 绑定 3 层 1024 × 1024 图层（`icon_3d_layer_{0,1,2}.png`，其中 `layer_0` 为全不透明 RGB）及对应距离场（`icon_3d_sdf_{0,1,2}.png`）。
- **核心验证命令**：
  ```bash
  export ANDROID_HOME="$HOME/Library/Android/sdk"
  export ANDROID_SDK_ROOT="$ANDROID_HOME"
  # 1. 运行全量单元测试（SpaceProCoreLogicTest + SpaceProV2FlowsTest）、Lint 与 APK 构建
  (cd android && ./gradlew :spacepro:testDebugUnitTest :spacepro:lintDebug :spacepro:assembleDebug :spacepro:assembleRelease --console=plain)
  # 2. 国际化与隐私零泄露校验
  python3 scripts/app/android_i18n_check.py
  python3 scripts/privacy_check.py
  # 3. 16 KB ELF 页对齐（0x4000）校验
  "$ANDROID_HOME/build-tools/35.0.0/zipalign" -c -P 16 4 android/spacepro/build/outputs/apk/debug/spacepro-debug.apk
  ```
- **Vibe Lab 发布**：`android/spacepro/vibelab.yaml` 已按官方 `pico-release-cli` schema 配置（`icon: src/main/res/mipmap-xxxhdpi/ic_spatial_launcher.png`，`tech_stack: android_spatial`）；详见下方英文发布步骤。

---

<a id="english-guide"></a>
## English Guide

### 1. Zero-Friction `persona-hub pair --android` Auto-Pairing & Connection Paths

Space Pro leads directly with live Mac Persona Hub discovery and pairing rather than an empty credential form or demo banner:

1. **Cold-Start Loopback Health Probe (`LocalHubProbeState`)**
   - When unpaired on cold start, `SpatialAppController.bootstrap()` automatically probes `http://127.0.0.1:18660/api/v1/health`.
   - Once a healthy local Mac Hub responds, the cockpit presents a calm Cloud Crystal **Mac Hub Ready / Connect Mac Hub** card for 1-pinch entry. If an encrypted hub pairing is already saved in `SecureHubStore`, Space Pro reconnects immediately.
2. **One-Command Wireless Auto-Pairing (`scripts/spacepro-auto-pair.sh`)**
   - Verifies `http://127.0.0.1:18660/api/v1/health` on your Mac and inspects available local Agent runtimes (`claude`, `codex`, `agy`, `herdr`, `orca`).
   - Binds `adb reverse tcp:18660 tcp:18660` and `adb reverse tcp:18662 tcp:18662` over wireless ADB (`127.0.0.1:15555` preferred) or USB.
   - Invokes `persona-hub pair --android` silently in-process, rewrites the `persona://pair?...` URI to loopback `http://127.0.0.1:18660` (keeping `tls=18662` and SPKI pin `fp`), and dispatches `persona.spacepro.EXTRA_AUTO_PAIR=true` to `persona.spacepro.platform.LaunchActivity`.
   - Inside the headset, `SpatialAppController.autoPairFromIntent` silently redeems the short-lived `jp_` code for a durable `jd_` device token, encrypts it in AndroidKeyStore AES-256-GCM (`SecureHubStore`), scrubs all intent extras immediately, and lands directly on the live **Assistant** workspace.

```bash
# Dry-run: verify Mac Hub health, local Agent runtimes, and adb reverse tunnels (no token minted)
scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555 --dry-run

# Zero-friction auto-pair (in-process redaction; never echoes tokens, fingerprints, or dat= URIs)
scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555
```

3. **Security Invariants & Remote Hub Parity**
   - **Strict Loopback Silent Auto-Pair Guard (`PairingInputParser.isSilentAutoPairAllowed`)**: Exported `BROWSABLE` `LaunchActivity` never allows silent hub replacement for non-loopback targets, even if an external intent sets `EXTRA_AUTO_PAIR=true`. Only strict loopback hosts (`127.0.0.1`, `localhost`, `[::1]`, `[::ffff:127.0.0.1]`) on `18660`/`18662` (or a custom loopback port when paired with `EXTRA_AUTO_PAIR=true`) bypass confirmation; all LAN or remote URIs route through interactive replacement confirmation.
   - **Defense-in-Depth Redaction**: `ParsedPairingInput.toString()`, `SecureHubStore.StoredHub.toString()`, `HubWebAccess.toString()`, and `RemoteScreenTarget.toString()` redact bearer/pairing tokens. `scripts/spacepro-auto-pair.sh` filters `persona://pair`, `token=`, `fp=`, `dat=`, `hub=`, `jp_`, and `jd_` from any error diagnostics.
   - **Remote Hub Sign-In Paths**:
     - **OPAQUE RFC 7636 PKCE Browser Password Sign-In (`SpaceProPasswordLogin`)**: Enforces strict HTTPS origin validation -> `GET /api/v1/auth/password/state` -> `/login/device` -> `persona://password-login` callback -> `POST /api/v1/auth/password/exchange`.
     - **Headset Camera Macro QR Scanner (`QrPairingScanActivity`)**: Uses PICO Space Pro's autofocus camera + ZXing decoder, alongside PICO's system QR center hook and manual link paste.

### 2. Live Mac Claude Code / Codex / Antigravity Session Sync & Full Hub Parity

- **Hierarchical Live Agent Tree (`AgentsPane` / `MachineAgentTree`)**
  - Automatically syncs live **Claude Code**, **Codex**, **Antigravity (`agy`)**, **Herdr**, and **Orca** sessions from every connected computer and groups them by **Computer -> Repository -> Worktree (branch) -> Live Sessions**.
  - Orders sessions by urgency (`NeedsYou` -> `Working` -> recency) with pulsing semantic dots and 1-pinch inline **Approve / Allow / Deny** (`>= 24 dp` destructive gap), **Answer**, **Interrupt (`interruptSession`)**, **Inspect (Subwindow)**, **Open in New Window (`DetachedAgentWindow`)**, and per-computer **Remote Screen**.
- **Zero-Dead-Agent Quick-Start (`+ New session`)**
  - Both the header and empty state in `AgentsPane` offer a calm **`+ New session`** strip for **Claude Code** (`claude`), **Codex** (`codex`), and **Antigravity** (`agy`).
  - `SpatialAppController.startQuickAgentSession(machineId, agent, cwd)` resolves launchers and recent repositories via `HttpAgentCreationService`, posts `POST /api/v1/sessions`, and opens the newly spawned live session directly in the companion `Subwindow`.
- **1:1 Main-Branch Hub Parity (`HubParityWebPane` + Live Kotlin APIs)**
  - Secondary sidebar workspace destinations expose **Inbox (`/inbox`)**, **To-dos (`/todos`)**, **Knowledge (`/kb`)**, **Token usage (`/overview` + native Today / 7d / 30d strip)**, **Machines & Files (`/machines`)**, **Extensions (`/settings?tab=extensions`)**, and embedded **Hub Settings (`/settings`)**.
  - Native Kotlin APIs (`HttpInboxAssistantTransport`, `HttpTasksApi`, `HttpAssistantManagement`, `HttpExtensionManagement`, `HttpMachineManagement`, `HubSessionFiles`) populate live sidebar counters and usage summaries.
  - Embedded Hub WebViews pass credentials strictly in the URL fragment (`#token=`, consumed and stripped by `web/src/lib/auth.ts`). Loopback pairings prefer `http://127.0.0.1:18660` so embedded `ws://` WebSockets connect cleanly without self-signed WSS blocks; remote HTTPS hubs enforce SPKI preflight pinning (`RfbProtocol.verifyPinnedHubTls`) and same-origin locking (`RfbProtocol.isSameHubOrigin`).

### 3. Vision Pro Shell Alignment (`docs/apple/vision.md`) & Capabilities Beyond visionOS

`:spacepro` preserves Persona's [`docs/SUPER_RULES.md`](../SUPER_RULES.md) and aligns directly with the visionOS shell described in [`docs/apple/vision.md`](../apple/vision.md), while unlocking PICO OS 6 hardware capabilities unavailable on visionOS:

| Spatial Capability | visionOS (`docs/apple/vision.md`) | PICO Space Pro (`android/spacepro`) |
| --- | --- | --- |
| Primary Shell (Super Rule 3) | Leading vertical `TabView` ornament with Assistant & Agents tabs and per-tab badges | Viewpoint-following vertical `TabBar` (`MainCockpitWindow`) with **Assistant** and **Agents** only (`assistantNeedsYouCount` / `agentNeedsYouCount` `NumberBadge`); secondary workspace destinations and Settings live in the 308 dp Cloud Crystal glass sidebar |
| Floating Bottom "Needs You" Ornament | `.ornament(attachmentAnchor: .scene(.bottom))` showing combined badge sum; **Go** jumps to longest-waiting item; hidden at 0 | **`VisionNeedsYouOrnament`**: Cloud Crystal floating bottom glass pill combining `assistantNeedsYouCount + agentNeedsYouCount` (mirror & supervisor-held cards excluded) with 1-pinch **Go →** jumping straight to the oldest waiting interaction (or cycling), `Spring.DampingRatioNoBouncy` motion, completely unmounted at `0` |
| Detached Multi-Agent Windows | `WindowGroup("对话", id: "chat", for: SessionKey.self)` pop-out windows | **`persona_agent_window`** (`Form.Planar`, 960 × 680 dp, `DetachedAgentWindow`): side-by-side chat/approvals deck + live VT terminal (`ScrollbackGrid`), 1-pinch **Interrupt**, and `SpatialLocale` context wrapping |
| Companion Inspector Subwindow | Pushed navigation stack inside window | Attached right **`Subwindow`** (`SubwindowPlacement.Right`, 360 dp) switching smoothly between Terminal, Chat, and Approvals without leaving the cockpit |
| Audio-Reactive 3D Voice Orb | Shared iOS `AVAudioSession` call audio; no volumetric companion orb | **`persona_voice_orb_window`** (`Form.Volumetric`, 540 × 520 × 360 dp, `VoiceOrbVolumeWindow`): Z-layered `Box3D` + PICO `SpatialView` 3D sphere core pulsing live with `SpaceProVoiceEngine` (real 16 kHz mono `PCM_16BIT` `AudioRecord` + hardware `AcousticEchoCanceler` & `NoiseSuppressor`, perceptual RMS & 16-band spectrum, VAD, API 35 `SpeechRecognizer` `EXTRA_AUDIO_SOURCE` pipe with OEM fallback, runtime `RECORD_AUDIO` prompt, and 1-pinch **Send / Listen / Interrupt**) |
| Floating Remote Screen | Sample-buffer VNC PiP unavailable | **`persona_remote_screen_window`** (`Form.Planar`, 1120 × 700 dp, `RemoteScreenWindow`): independent spatial display streaming pinned-TLS Hub `/screen/<machine>` or direct RFB/VNC with view-only / interactive toggle |
| Headset Camera QR Pairing | Headset camera unavailable to third-party apps; paste link only | **`QrPairingScanActivity`**: macro-autofocus headset camera QR scanner + ZXing validation + PICO system QR center hook |
| 6DoF Controller Back & Haptics | No controller haptics | `android:enableOnBackInvokedCallback="true"` maps Back / Y / B via `LaunchActivity` to `SpatialAppController.handleBackNavigation()` (`Subwindow -> Settings -> Embedded WebView -> moveTaskToBack`); `rememberSpatialConfirmHaptic()` fires strictly on explicit Approvals & Voice Send (zero hover buzz) |
| Cloud Crystal Ergonomics & Super Rules | visionOS glass & `VisionTokens` | Single-layer glass, concentric radii (`28 dp − 12 dp = 16 dp`), `>= 60 dp` hit targets (`SpatialTokens.HitMin`), `>= 16 dp` spacing, `>= 24 dp` destructive separation, `>= 17 sp` body scale, collapsed tool groups (Super Rule 2), immediate `Processing` optimistic send feedback (Super Rule 5) |

### 4. Agent Skill Usage (`skills/persona-spacepro/SKILL.md`)

Persona ships a dedicated Agent Skill at [`skills/persona-spacepro/SKILL.md`](../../skills/persona-spacepro/SKILL.md) so any AI coding agent (Claude Code, Codex, Antigravity, etc.) can build, verify, deploy, and auto-pair Space Pro reproducibly:

```bash
# 1. Run all JVM unit tests and assemble arm64-v8a debug APK
cd android
./gradlew :spacepro:testDebugUnitTest :spacepro:assembleDebug --console=plain

# 2. Install onto PICO Space Pro (wireless 127.0.0.1:15555 preferred, or USB serial)
adb -s 127.0.0.1:15555 install -r android/spacepro/build/outputs/apk/debug/spacepro-debug.apk

# 3. Verify local Hub + reverse tunnels (dry-run), then auto-pair silently
scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555 --dry-run
scripts/spacepro-auto-pair.sh --serial 127.0.0.1:15555
```

Hard safety rules enforced by the skill:
- Never print, log, echo, commit, or paste `persona-hub pair` output, `jp_` / `jd_` tokens, `am start` `dat=` lines, `~/.persona/` secrets, or personal hostnames/private IPs.
- Never use `rm -rf`.
- Guide users on remote non-loopback hubs to Headset QR Scan, Paste Pairing Link, or OPAQUE Password Sign-In inside Connection Settings.

### 5. Native Module Architecture (`android/spacepro`) & WebSpatial Track (`web/`)

- **Reused Core Modules**: `:spacepro` shares `android/core/contracts`, `android/core/domain`, `android/core/hub`, `android/core/demo`, and `android/core/terminal` rather than duplicating protocol or domain state machines.
- **Build Configuration**:
  - `android/settings.gradle.kts` scopes Volcengine Maven strictly to `com.pico.*` artifacts and includes `:spacepro`.
  - `android/spacepro/build.gradle.kts` pins PICO Spatial BOM `6.3.4`, `compileSdk = 35` / `minSdk = 35` / `targetSdk = 35` / `arm64-v8a`, `jniLibs.useLegacyPackaging = false` (16 KB ELF alignment), and excludes upstream `androidx.compose.ui:{ui,ui-graphics,ui-text}` and `androidx.compose.foundation:foundation`.
  - `android/spacepro/src/main/res/values/drawables_3d.xml` declares the 3-layer `PXRC-Package-R1001` 1024 × 1024 spatial launcher icon (`icon_3d_layer_{0,1,2}.png` with opaque `layer_0` + `icon_3d_sdf_{0,1,2}.png`) and `mipmap-xxxhdpi/ic_spatial_launcher.png`.
- **WebSpatial React 2.0 Track (`web/`)**:
  - Uses `@webspatial/react-sdk@2.0.0` and `@webspatial/core-sdk@2.0.0` loaded dynamically in `web/src/main.tsx` only on spatial runtimes (zero 2D overhead).
  - `web/public/manifest.webmanifest` declares `xr_main_scene` (`1280 × 780`, `world_scaling: "dynamic"`, `world_alignment: "gravityAligned"`, `baseplate_visibility: "hidden"`).
  - Instant launch without APK install: `pico-cli url launch --manifest-url https://<hub-address>/manifest.webmanifest`.

### 6. Localization (`en`, `zh-Hans`, `ja`)

All user-facing copy ships synchronously in Simplified Chinese, English, and Japanese ([`docs/protocol/i18n.md`](../protocol/i18n.md)):
- Native `:spacepro`: `values/strings.xml`, `values-zh/strings.xml`, `values-ja/strings.xml` — verified by `scripts/app/android_i18n_check.py` and `SpaceProV2FlowsTest.stringResourcesMaintainCompleteParityAcrossEnglishChineseAndJapanese`.
- Detached windows (`DetachedAgentWindow`, `RemoteScreenWindow`, `VoiceOrbVolumeWindow`) wrap their local Compose context with `SpatialLocale.wrapContext` so language switching stays consistent across every spatial container.
- WebSpatial (`web/`): `web/src/i18n/locales/{en,zh-Hans,ja}/{agentmenus,machines-machinedetail,spatial}.json`, verified by `web/src/i18n/catalog.test.ts`.

### 7. Local Build, Verification, Signing & Vibe Lab Publishing

#### Prerequisites
- **JDK 21** (`jvmToolchain(21)` for Gradle 9.8.2).
- **Android SDK** (`platform-tools`, `platforms;android-35`, `build-tools;35.0.0`, plus `platforms;android-37.0` / `build-tools;37.0.0` for sibling `:app` configuration).
- **PICO CLI** (`pico-cli doctor --format json`) for icon regeneration and Vibe Lab release management.

#### Build & Automated Verification
```bash
export JAVA_HOME="$(/usr/libexec/java_home -v 21)"
export ANDROID_HOME="$HOME/Library/Android/sdk"
export ANDROID_SDK_ROOT="$ANDROID_HOME"

# Unit tests (SpaceProCoreLogicTest + SpaceProV2FlowsTest), Android Lint, Debug & Release APKs
(cd android && ./gradlew :spacepro:testDebugUnitTest :spacepro:lintDebug :spacepro:assembleDebug :spacepro:assembleRelease --console=plain)

# Verify 16 KB (0x4000) page alignment and APK metadata
APK=android/spacepro/build/outputs/apk/debug/spacepro-debug.apk
"$ANDROID_HOME/build-tools/35.0.0/zipalign" -c -P 16 4 "$APK"
"$ANDROID_HOME/build-tools/35.0.0/aapt2" dump badging "$APK" | grep -E "package:|targetSdkVersion:|native-code:|launchable-activity:"

# Verify i18n completeness and zero privacy/secret leaks
python3 scripts/app/android_i18n_check.py
python3 scripts/privacy_check.py

# WebSpatial checks
(cd web && npm run check:deps && npm run lint && npm run typecheck && npx vitest run src/lib/spatial.test.ts src/i18n/catalog.test.ts src/lib/manifest.test.ts && npm run build && npm run build:core-only)
```

Optional overrides for production package IDs and versions:
```bash
(cd android && ./gradlew :spacepro:assembleRelease \
  -PpersonaSpaceProApplicationId=com.example.yourorg.persona.spacepro \
  -PpersonaSpaceProVersionCode=1 \
  -PpersonaSpaceProVersionName=V1.0.0)
```

#### Sign & Publish via PICO Vibe Lab (`pico-release-cli`)
Never commit release keystores or passwords. Align and sign the release APK locally:
```bash
"$ANDROID_HOME/build-tools/35.0.0/zipalign" -f -P 16 4 \
  android/spacepro/build/outputs/apk/release/spacepro-release-unsigned.apk \
  spacepro-release-aligned.apk

"$ANDROID_HOME/build-tools/35.0.0/apksigner" sign \
  --ks /path/to/your-release.keystore \
  --ks-key-alias <key-alias> \
  --out spacepro-release-signed.apk \
  spacepro-release-aligned.apk

"$ANDROID_HOME/build-tools/35.0.0/apksigner" verify --verbose spacepro-release-signed.apk
```

`android/spacepro/vibelab.yaml` follows the official `pico-release-cli` schema (`category: application`, `tech_stack: android_spatial`, `icon: src/main/res/mipmap-xxxhdpi/ic_spatial_launcher.png`, `version.name: V1.0.0`):
```bash
cd android/spacepro
pico-release-cli login
pico-release-cli init --from-app <your-app-id>
pico-release-cli add --apk /path/to/spacepro-release-signed.apk
pico-release-cli commit
pico-release-cli push
pico-release-cli state
```

#### PICO Store Submission Checklist
- Production `applicationId` passed via `-PpersonaSpaceProApplicationId` (replace `com.example.persona.spacepro`).
- Release APK signed with a release keystore (`v2`/`v3`), verified with `zipalign -c -P 16 4`, uncompressed `.so` storage (`compress_type == 0`), and `PT_LOAD p_align >= 0x4000`.
- `PXRC-Package-R1001` 3-layer 1024 × 1024 spatial icon (`icon_3d_layer_{0,1,2}.png` + `icon_3d_sdf_{0,1,2}.png`, opaque `layer_0`) verified via `aapt2 dump resources`.
- `CAMERA` (QR pairing) and `RECORD_AUDIO` (3D Voice Orb dictation with hardware AEC) permission rationales declared in the store privacy listing.
- On-headset visual verification completed on PICO Space Pro in both dark/light environments and mixed-reality passthrough.
