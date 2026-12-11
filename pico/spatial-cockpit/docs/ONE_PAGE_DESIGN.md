# Persona 空间指挥舱 — 1 页设计方案（PICO Space Program 2026 · Spatial 赛道）

## 1. 核心痛点与空间破局
并行驱动 4–6 个 AI 编程/任务 Agent 时，最痛的损耗不是算力慢，而是**某个 Agent 卡在高危操作确认弹窗（如 DDL 迁移、缓存清理）无人察觉，切回桌面才发现白等半小时**。「Persona 空间指挥舱」把多 Agent 放进 PICO 三维空间：**方位听声辨位 → 转头注视锁定 → 捏合秒批放行 → 语音追加指令**，将被动轮询变为零切换的空间直觉指挥。

## 2. 多窗口与 3D 空间布局（4 类容器协同）
| 容器 ID | PICO 容器形态 | 默认尺寸 / 空间排布 | 核心职责 |
| :--- | :--- | :--- | :--- |
| `Default` | `DefaultWindowContainer` (`Form.Planar` + Vibrant 玻璃) | `1280×760 dp` 正前方主视场 | **项目分组总览舱**：按项目聚合 Agent 卡片、进度与「挽回空等时间」指标；含视点跟随 `TabBar`、集中快审 `Subwindow` 与底部战术 `Toolbar` |
| `agent_window` | `WindowContainer` (`Form.Planar`，按 `tag=agentId` 多实例并发) | `620×720 dp` 环绕主舱两侧自由悬浮 | **单 Agent 独立窗**：实时对话/工具流、步骤流水线、内嵌高亮待确认卡、单窗语音/预设指令栏 |
| `orb_radar_volume` | `WindowContainer` (`Form.Volumetric` 体积容器) | `920×540×920 dp` 桌面级全息沙盘 | **3D 状态光球阵列**：ECS 实时驱动球体+公转光环+点光源（青蓝运行 / 琥珀高频脉冲待确认 / 翠绿完成 / 珊瑚红异常）与悬浮铭牌 |
| `mr_command_stage` | `Stage` (`StageStyle.Mixed` 彩色透视 MR) | 半径 `1.4 m`、`-52° ~ +52°` 环绕弧 | **MR 环绕指挥场**：5 颗 3D Agent 光球悬浮于真实书桌前方扇形轨道，叠加底部紧凑全息 HUD |

## 3. 多模态空间交互与模拟器闭环兜底
- **视线锁定（Gaze Lock）**：通过 `EyeTrackingProvider`（无眼动权限时自动降级 `HMDTrackingProvider` 头部射线）计算视线与各 3D 光球夹角，`< 17.5°` 自动高亮锁定目标光环。
- **手势审批（防抖边沿触发 + 700ms 冷却）**：
  - **允许（Approve）**：注视待确认 Agent 时 **右手食指捏合**（`rightPinch >= 0.80`）或 **3D 光球点选**（`detectSpatialTapGesture`）。
  - **拒绝（Reject）**：注视待确认 Agent 时 **左手食指捏合**（`leftPinch >= 0.80`）或 **双手空间旋拧拨开**（`detectSpatialRotateGesture` 旋转角 `>= 18°`），自动引导 Agent 切换安全回退分支。
- **空间语音下令**：接入 Android `SpeechRecognizer` 定向投递至当前注视 Agent（支持自然语言直接说“允许并先备份”放行确认卡）。
- **模拟器 100% 可跑兜底**：针对无眼手硬件的 PICO 模拟器，内置水平转头角滑块（`-60°~+60°`）、模拟左右手捏合热键与一键模拟语音胶囊，兼容 `pico-cli emulator input mode eye_hand`。

## 4. 空间音频设计
- **3D HRTF 对象声源**：每个 Agent 的 3D 光球 `Entity` 挂载 `ObjectAudioComponent`（`DistanceAttenuationMode.INVERSE_SQUARED` + `Directivity`），加载单声道无损 WAV（待确认双音脉冲 `880→1318Hz`、放行大三和弦、拒绝低频双脉冲、完成清脆钟声），声像严格来自该 Agent 的空间方位角（如右偏 `+26°`）。
- **2D 窗口双声道方位兜底**：未展开 3D 容器时自动按 `sin(azimuth)` 等功率声像分配器实时合成左右声道提示音，确保任何窗口组合下都能“听声辨位”。

## 5. 技术选型与数据层解耦
- **技术栈**：Kotlin `2.0.0` + Jetpack Compose + **PICO Spatial SDK BOM `6.3.4`**（`core`、`ui:{platform,foundation,design}`、`tracking`、`sense`）+ AGP `8.8.2`（`compileSdk/targetSdk = 35`，16KB 页对齐），配套 `@picoxr/pico-cli` 调试流。
- **数据层接口 `AgentGateway`**：
  - `MockAgentGateway`：内置 3 个项目组 × 5 个并发 Agent 自动演进协程引擎，定时生成高真实感确认阻塞与音频告警事件。
  - `HttpAgentGateway` + `AgentBackendHttpTransport`：**仅定义纯接口与 DTO 契约，零默认地址、零域名、零令牌**，未注入配置时安全拦截外发。
