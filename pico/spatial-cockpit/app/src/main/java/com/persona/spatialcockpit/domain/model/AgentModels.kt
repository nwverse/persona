package com.persona.spatialcockpit.domain.model

import kotlin.math.PI
import kotlin.math.cos
import kotlin.math.sin

enum class AgentStatus(val labelZh: String) {
    RUNNING("运行中"),
    WAITING_CONFIRMATION("卡住待确认"),
    COMPLETED("已完成"),
    FAILED("执行异常")
}

enum class RiskLevel(val labelZh: String) {
    LOW("低风险"),
    MEDIUM("中风险"),
    HIGH("高危操作")
}

enum class StepState {
    COMPLETED,
    ACTIVE,
    BLOCKED,
    PENDING,
    FAILED
}

enum class MessageSender(val labelZh: String) {
    USER("指挥官"),
    AGENT("Agent"),
    TOOL("工具沙箱"),
    SYSTEM("空间仲裁")
}

enum class ConfirmationDecision {
    APPROVE,
    REJECT
}

enum class DecisionSource(val labelZh: String) {
    GAZE_PINCH("注视 + 右手捏合"),
    LEFT_PINCH_REJECT("注视 + 左手捏合"),
    SPATIAL_ROTATE("双手空间旋拧"),
    SPATIAL_ORB_TAP("3D 光球点选"),
    VOICE_COMMAND("空间语音指令"),
    PANEL_BUTTON("空间窗口按钮")
}

enum class CommandInputMode(val labelZh: String) {
    VOICE("语音指令"),
    TEXT("文本指令"),
    QUICK_PRESET("战术快捷令")
}

enum class SpatialAlertType {
    CONFIRMATION_REQUIRED,
    APPROVED,
    REJECTED,
    TASK_COMPLETED,
    TASK_FAILED
}

data class SpatialSlot(
    val slotIndex: Int,
    val azimuthDeg: Float,
    val elevationMeters: Float,
    val radiusMeters: Float,
    val directionLabel: String
) {
    val xMeters: Float
        get() {
            val rad = azimuthDeg * (PI.toFloat() / 180f)
            return radiusMeters * sin(rad)
        }

    val yMeters: Float
        get() = elevationMeters

    val zMeters: Float
        get() {
            val rad = azimuthDeg * (PI.toFloat() / 180f)
            return -radiusMeters * cos(rad)
        }
}

data class AgentStep(
    val index: Int,
    val title: String,
    val detail: String,
    val state: StepState
)

data class ChatMessage(
    val id: String,
    val sender: MessageSender,
    val content: String,
    val timestampLabel: String,
    val isVoiceOrigin: Boolean = false
)

data class PendingConfirmation(
    val id: String,
    val agentId: String,
    val agentName: String,
    val projectName: String,
    val title: String,
    val commandPreview: String,
    val impactSummary: String,
    val riskLevel: RiskLevel,
    val createdAtEpochMs: Long,
    val waitingSeconds: Int,
    val directionLabel: String,
    val azimuthDeg: Float
)

data class AgentSession(
    val id: String,
    val name: String,
    val roleTag: String,
    val projectId: String,
    val projectName: String,
    val status: AgentStatus,
    val progress: Float,
    val currentStepIndex: Int,
    val steps: List<AgentStep>,
    val messages: List<ChatMessage>,
    val pendingConfirmation: PendingConfirmation?,
    val spatialSlot: SpatialSlot,
    val totalBlockedSeconds: Int = 0
) {
    val currentStepTitle: String
        get() = steps.getOrNull(currentStepIndex)?.title ?: "待命"
}

data class AgentProjectGroup(
    val id: String,
    val name: String,
    val subtitle: String,
    val agents: List<AgentSession>
) {
    val waitingCount: Int
        get() = agents.count { it.status == AgentStatus.WAITING_CONFIRMATION }

    val runningCount: Int
        get() = agents.count { it.status == AgentStatus.RUNNING }
}

data class SpatialAlertEvent(
    val eventId: String,
    val agentId: String,
    val agentName: String,
    val alertType: SpatialAlertType,
    val spatialSlot: SpatialSlot,
    val summary: String,
    val timestampMs: Long
)

data class CockpitMetrics(
    val totalAgents: Int,
    val runningCount: Int,
    val waitingCount: Int,
    val completedCount: Int,
    val failedCount: Int,
    val resolvedConfirmations: Int,
    val savedWaitMinutesEstimate: Int
)
