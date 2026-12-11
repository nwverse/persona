# Persona 空间指挥舱（Persona Spatial Cockpit）

> **PICO Space Program 2026 · Spatial 空间应用赛道参赛作品**  
> 用空间方位音频、3D 状态光球与「转头注视 + 捏合秒批」终结多 AI Agent 协作中「卡在确认弹窗没人发现、白等半小时」的核心痛点。

## 1. 痛点故事与产品概述

当开发者同时驱动 4–6 个 AI 编程与任务 Agent（后端协议重构、数据库迁移、XR 界面构建、自动化测试）时，在传统 2D 桌面上切屏巡检极易漏掉某个后台窗口弹出的高风险确认请求（例如 DDL 锁表迁移、清理构建目录、修改系统权限），往往切回来才发现 Agent 已经静默卡住半小时。

**Persona 空间指挥舱**基于 **PICO Spatial SDK 6.3.4（Android + Kotlin Compose）** 将多 Agent 指挥工作流空间化：
- **多窗口环绕编排**：正前方悬浮「按项目分组的总览指挥舱」与「集中快审子窗口（Subwindow）」，任意 Agent 可一键弹出为**多扇并排悬浮的独立空间窗口**（实时对话流 + 步骤时间线 + 内嵌确认卡）。
- **3D 全息状态光球**：通过 `Form.Volumetric` 体积窗口与 `StageStyle.Mixed` 混合现实舞台，用 PICO ECS 实时渲染 5 颗悬浮球体 + 自转轨道光环 + 动态点光源（运行中青蓝呼吸、卡住待确认琥珀高频脉冲、已完成翡翠稳态、异常珊瑚红警示）。
- **听声辨位空间音频**：每个 Agent 的 3D 光球实体绑定独立的 `ObjectAudioComponent`（平方反比距离衰减 + 声源指向性），哪个方位的 Agent 卡住，双音告警就从那个方向传来。
- **注视 + 手势秒批 & 语音下令**：顺着声音转头注视对应光球锁定视线，**右手捏合即「允许」放行**，**左手捏合或双手旋拧即「拒绝」并切入安全回退分支**，也可直接用空间语音给目标 Agent 追加指令。

## 2. 系统架构图

```mermaid
flowchart TB
    subgraph UI["PICO OS 6 多容器空间表现层 (Compose + SpatialUI + ECS)"]
        W1["DefaultWindowContainer (Planar 1280x760dp)<br/>项目分组总览舱 + 视点跟随 TabBar + Toolbar"]
        SW["Subwindow<br/>Needs You 集中快审抽屉"]
        W2["WindowContainer: agent_window (Planar 多实例)<br/>独立 Agent 窗口：对话流 + 步骤 + 确认卡"]
        W3["WindowContainer: orb_radar_volume (Volumetric)<br/>3D 状态光球沙盘 + SpatialView"]
        ST["Stage: mr_command_stage (Mixed Passthrough)<br/>1.4m 环绕弧 3D 光球星座 + MR HUD"]
    end

    subgraph Spatial["空间感知与反馈引擎 (Spatial Core / Tracking / Audio)"]
        ECS["OrbPulseSystem + ModelEntity<br/>Sphere/Torus PBR 发光材质 + PointLight"]
        AUD["SpatialAlertAudioEngine<br/>ObjectAudioComponent 3D 点声源 + 双声道方位回退"]
        TRK["SpatialGazeHandTracker + GazeGestureArbiter<br/>Eye/HMD 注视锁定 + 右手捏合允许 / 左手捏合与旋拧拒绝"]
        VOC["VoiceCommandController<br/>SpeechRecognizer 实时语音 + 模拟器预设胶囊"]
    end

    subgraph Data["解耦数据层 (Domain & Gateway SPI)"]
        GW["AgentGateway 接口"]
        MOCK["MockAgentGateway (默认激活)<br/>3 项目 x 5 Agent 自动演进 + 定时确认卡闭环"]
        HTTP["HttpAgentGateway + AgentBackendHttpTransport<br/>纯接口契约预留（零地址 / 零令牌）"]
    end

    W1 --> SW
    W1 -->|"openWindowContainer(tag=agentId)"| W2
    W1 -->|"openWindowContainer"| W3
    W1 -->|"openStage(Mixed)"| ST
    W3 --> ECS
    ST --> ECS
    ECS --> AUD
    TRK --> GW
    VOC --> GW
    W1 --> GW
    W2 --> GW
    GW --> MOCK
    GW -.->|"后续注入外部配置"| HTTP
```

## 3. 构建与运行指南

```bash
# 1. 重新生成空间音频 WAV 与 3D 分层启动图标 PNG（零第三方库依赖）
python3 scripts/generate_assets.py

# 2. 配置本机 Android SDK API 35 路径（勿提交 local.properties）
echo "sdk.dir=$HOME/Library/Android/sdk" > local.properties

# 3. 编译 Debug APK 并运行闭环单元测试
./gradlew assembleDebug testDebugUnitTest

# 4. 在 PICO 模拟器或真机安装运行
npx @picoxr/pico-cli emulator start
npx @picoxr/pico-cli emulator input mode eye_hand
npx @picoxr/pico-cli app install app/build/outputs/apk/debug/app-debug.apk
npx @picoxr/pico-cli app launch com.persona.spatialcockpit
```

## 4. PICO Space Program 2026 六大评分维度对应点

| 评分维度（分值） | 官方评审关注点 | 本作品对应实现亮点 |
| :--- | :--- | :--- |
| **01 创新（25 分）** | 独特创新亮点、第一次的空间原生体验 | 首创**「多 AI Agent 空间听声辨位 + 注视捏合秒批」**交互范式，把枯燥易漏的终端确认框变成三维声光直觉反应 |
| **02 界面视觉（15 分）** | 好看舒适、UI 完整统一 | 深空高对比毛玻璃材质（`Material.Regular`）、PBR 自发光 3D 光球 + 动态点光源、双层 3D 启动图标与 SDF |
| **03 交互体验（15 分）** | **多窗口基本要求**，运用 3D、空间交互、空间音频、MR | 同时覆盖 **主总览窗 + 多实例独立 Agent 窗 + Subwindow + Volumetric 3D 窗 + Mixed MR Stage**，打通注视捏合、旋拧、HRTF 音频与空间无障碍 |
| **04 功能设计（25 分）** | 核心功能成立、解决真实需求 | 精准解决多 Agent 并行「卡弹窗白等半小时」痛点；支持项目分组、风险分级确认、语音改道与「挽回空等时间」量化统计 |
| **05 完成度（10 分）** | 完整闭环、可二次开发扩展加分 | 内置 3 项目 × 5 Agent 自动演进闭环与模拟器全功能兜底；`AgentGateway` 接口清晰隔离 Mock 与零凭据 HTTP 适配器，附完整单元测试 |
| **06 路演表现（10 分）** | 现场 3 分钟演示节奏与稳定性 | 内置「触发新卡点音效」「演进倍速切换」「一键重置路演剧本」三大控场开关，保障现场演示零翻车 |

## 5. 3 分钟路演讲稿要点
详见 [`docs/PITCH_3MIN.md`](./docs/PITCH_3MIN.md) 与 [`docs/ONE_PAGE_DESIGN.md`](./docs/ONE_PAGE_DESIGN.md)。

## 6. 许可证
SPDX-License-Identifier: Apache-2.0
