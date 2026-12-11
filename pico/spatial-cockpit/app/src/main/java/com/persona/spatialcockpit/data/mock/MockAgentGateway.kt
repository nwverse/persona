package com.persona.spatialcockpit.data.mock

import com.persona.spatialcockpit.domain.gateway.AgentGateway
import com.persona.spatialcockpit.domain.model.AgentProjectGroup
import com.persona.spatialcockpit.domain.model.AgentSession
import com.persona.spatialcockpit.domain.model.AgentStatus
import com.persona.spatialcockpit.domain.model.AgentStep
import com.persona.spatialcockpit.domain.model.ChatMessage
import com.persona.spatialcockpit.domain.model.CockpitMetrics
import com.persona.spatialcockpit.domain.model.CommandInputMode
import com.persona.spatialcockpit.domain.model.ConfirmationDecision
import com.persona.spatialcockpit.domain.model.DecisionSource
import com.persona.spatialcockpit.domain.model.MessageSender
import com.persona.spatialcockpit.domain.model.PendingConfirmation
import com.persona.spatialcockpit.domain.model.RiskLevel
import com.persona.spatialcockpit.domain.model.SpatialAlertEvent
import com.persona.spatialcockpit.domain.model.SpatialAlertType
import com.persona.spatialcockpit.domain.model.SpatialSlot
import com.persona.spatialcockpit.domain.model.StepState
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

class MockAgentGateway(
    private val dispatcher: CoroutineDispatcher = Dispatchers.Default,
    private val baseTickIntervalMs: Long = 1_500L
) : AgentGateway {

    override val gatewayName: String = "内置 Mock 空间演进引擎（模拟器闭环）"

    private val scope = CoroutineScope(SupervisorJob() + dispatcher)
    private val mutex = Mutex()
    private val idCounter = AtomicLong(100L)
    private var tickJob: Job? = null
    private var tickCount: Int = 0
    private var resolvedConfirmationCount: Int = 0

    private val _simulationSpeedFlow = MutableStateFlow(1.0f)
    override val simulationSpeedFlow: StateFlow<Float> = _simulationSpeedFlow.asStateFlow()

    private val _agentsFlow = MutableStateFlow(buildInitialAgents())
    override val agentsFlow: StateFlow<List<AgentSession>> = _agentsFlow.asStateFlow()

    private val _projectsFlow = MutableStateFlow(groupIntoProjects(_agentsFlow.value))
    override val projectsFlow: StateFlow<List<AgentProjectGroup>> = _projectsFlow.asStateFlow()

    private val _pendingConfirmationsFlow =
        MutableStateFlow(extractConfirmations(_agentsFlow.value))
    override val pendingConfirmationsFlow: StateFlow<List<PendingConfirmation>> =
        _pendingConfirmationsFlow.asStateFlow()

    private val _metricsFlow = MutableStateFlow(computeMetrics(_agentsFlow.value, 0))
    override val metricsFlow: StateFlow<CockpitMetrics> = _metricsFlow.asStateFlow()

    private val _spatialAlertsFlow = MutableSharedFlow<SpatialAlertEvent>(
        replay = 1,
        extraBufferCapacity = 32
    )
    override val spatialAlertsFlow: SharedFlow<SpatialAlertEvent> = _spatialAlertsFlow.asSharedFlow()

    override fun start() {
        if (tickJob?.isActive == true) return
        _agentsFlow.value.firstOrNull { it.status == AgentStatus.WAITING_CONFIRMATION }?.let { blocked ->
            emitAlert(
                agent = blocked,
                type = SpatialAlertType.CONFIRMATION_REQUIRED,
                summary = "${blocked.name} 在 ${blocked.spatialSlot.directionLabel} 请求确认：${blocked.pendingConfirmation?.title}"
            )
        }
        tickJob = scope.launch {
            while (isActive) {
                val speed = _simulationSpeedFlow.value
                if (speed <= 0.05f) {
                    delay(400L)
                    continue
                }
                val sleepMs = (baseTickIntervalMs / speed).toLong().coerceIn(250L, 5_000L)
                delay(sleepMs)
                advanceSimulationTick()
            }
        }
    }

    override fun stop() {
        tickJob?.cancel()
        tickJob = null
    }

    override fun setSimulationSpeed(multiplier: Float) {
        _simulationSpeedFlow.value = multiplier.coerceIn(0f, 4f)
    }

    override suspend fun resetDemoScenario() {
        mutex.withLock {
            tickCount = 0
            resolvedConfirmationCount = 0
            val initial = buildInitialAgents()
            publishStateLocked(initial)
            initial.firstOrNull { it.status == AgentStatus.WAITING_CONFIRMATION }?.let { blocked ->
                emitAlert(
                    agent = blocked,
                    type = SpatialAlertType.CONFIRMATION_REQUIRED,
                    summary = "剧本已重置：${blocked.name}（${blocked.spatialSlot.directionLabel}）等待权限确认"
                )
            }
        }
    }

    override suspend fun resolveConfirmation(
        agentId: String,
        confirmationId: String,
        decision: ConfirmationDecision,
        source: DecisionSource,
        note: String?
    ): Result<Unit> = mutex.withLock {
        val currentList = _agentsFlow.value
        val idx = currentList.indexOfFirst { it.id == agentId }
        if (idx < 0) {
            return Result.failure(IllegalArgumentException("未找到 Agent: $agentId"))
        }
        val agent = currentList[idx]
        val pending = agent.pendingConfirmation
        if (pending == null || pending.id != confirmationId) {
            return Result.failure(IllegalStateException("${agent.name} 当前无匹配的待确认项"))
        }

        resolvedConfirmationCount += 1
        val nextStepIdx = (agent.currentStepIndex + 1).coerceAtMost(agent.steps.lastIndex)
        val updatedSteps = agent.steps.mapIndexed { stepIndex, step ->
            when {
                stepIndex < nextStepIdx -> step.copy(state = StepState.COMPLETED)
                stepIndex == nextStepIdx -> step.copy(state = StepState.ACTIVE)
                else -> step.copy(state = StepState.PENDING)
            }
        }

        val actionSummary = when (decision) {
            ConfirmationDecision.APPROVE ->
                "【${source.labelZh} → 允许】已放行 `${pending.commandPreview}`，继续执行「${updatedSteps[nextStepIdx].title}」。"
            ConfirmationDecision.REJECT ->
                "【${source.labelZh} → 拒绝】已拦截高风险操作 `${pending.commandPreview}`，自动切换安全沙箱回退方案继续执行。"
        }
        val extraNote = if (!note.isNullOrBlank()) " 备注：$note" else ""

        val updatedAgent = agent.copy(
            status = AgentStatus.RUNNING,
            progress = (agent.progress + 0.22f).coerceAtMost(0.92f),
            currentStepIndex = nextStepIdx,
            steps = updatedSteps,
            pendingConfirmation = null,
            messages = (agent.messages + ChatMessage(
                id = nextId("msg"),
                sender = MessageSender.SYSTEM,
                content = actionSummary + extraNote,
                timestampLabel = nowTimeLabel()
            )).takeLast(18)
        )

        val nextList = currentList.toMutableList().apply { set(idx, updatedAgent) }
        publishStateLocked(nextList)
        emitAlert(
            agent = updatedAgent,
            type = if (decision == ConfirmationDecision.APPROVE) {
                SpatialAlertType.APPROVED
            } else {
                SpatialAlertType.REJECTED
            },
            summary = actionSummary
        )
        Result.success(Unit)
    }

    override suspend fun sendCommand(
        agentId: String,
        instruction: String,
        inputMode: CommandInputMode
    ): Result<Unit> = mutex.withLock {
        val trimmed = instruction.trim()
        if (trimmed.isEmpty()) {
            return Result.failure(IllegalArgumentException("指令内容不能为空"))
        }
        val currentList = _agentsFlow.value
        val idx = currentList.indexOfFirst { it.id == agentId }
        if (idx < 0) {
            return Result.failure(IllegalArgumentException("未找到目标 Agent: $agentId"))
        }
        val agent = currentList[idx]
        val userMsg = ChatMessage(
            id = nextId("msg"),
            sender = MessageSender.USER,
            content = trimmed,
            timestampLabel = nowTimeLabel(),
            isVoiceOrigin = inputMode == CommandInputMode.VOICE
        )

        val pending = agent.pendingConfirmation
        val normalized = trimmed.lowercase(Locale.ROOT)
        if (pending != null && (normalized.contains("允许") || normalized.contains("同意") || normalized.contains("approve") || normalized.contains("继续"))) {
            val withUserMsg = agent.copy(messages = (agent.messages + userMsg).takeLast(18))
            val tempList = currentList.toMutableList().apply { set(idx, withUserMsg) }
            publishStateLocked(tempList)
            return@withLock resolveConfirmationUnlocked(
                agentId = agentId,
                confirmationId = pending.id,
                decision = ConfirmationDecision.APPROVE,
                source = DecisionSource.VOICE_COMMAND,
                note = trimmed
            )
        }
        if (pending != null && (normalized.contains("拒绝") || normalized.contains("禁止") || normalized.contains("跳过") || normalized.contains("reject"))) {
            val withUserMsg = agent.copy(messages = (agent.messages + userMsg).takeLast(18))
            val tempList = currentList.toMutableList().apply { set(idx, withUserMsg) }
            publishStateLocked(tempList)
            return@withLock resolveConfirmationUnlocked(
                agentId = agentId,
                confirmationId = pending.id,
                decision = ConfirmationDecision.REJECT,
                source = DecisionSource.VOICE_COMMAND,
                note = trimmed
            )
        }

        val replyMsg = ChatMessage(
            id = nextId("msg"),
            sender = MessageSender.AGENT,
            content = "收到${inputMode.labelZh}：「$trimmed」。已重排执行计划并优先处理。",
            timestampLabel = nowTimeLabel()
        )

        val updatedSteps = agent.steps.mapIndexed { stepIdx, step ->
            if (stepIdx == agent.currentStepIndex) {
                step.copy(
                    title = "响应指令：${trimmed.take(18)}",
                    detail = trimmed,
                    state = StepState.ACTIVE
                )
            } else {
                step
            }
        }

        val revivedStatus = if (agent.status == AgentStatus.COMPLETED || agent.status == AgentStatus.FAILED) {
            AgentStatus.RUNNING
        } else {
            agent.status
        }

        val updatedAgent = agent.copy(
            status = revivedStatus,
            progress = if (revivedStatus == AgentStatus.RUNNING) agent.progress.coerceIn(0.18f, 0.85f) else agent.progress,
            steps = updatedSteps,
            messages = (agent.messages + userMsg + replyMsg).takeLast(18)
        )

        val nextList = currentList.toMutableList().apply { set(idx, updatedAgent) }
        publishStateLocked(nextList)
        Result.success(Unit)
    }

    override suspend fun triggerImmediateConfirmationDemo(targetAgentId: String?): Result<String> =
        mutex.withLock {
            val currentList = _agentsFlow.value
            val candidateIdx = if (targetAgentId != null) {
                currentList.indexOfFirst { it.id == targetAgentId }
            } else {
                currentList.indexOfFirst { it.status == AgentStatus.RUNNING }
                    .takeIf { it >= 0 }
                    ?: currentList.indexOfFirst { it.status != AgentStatus.WAITING_CONFIRMATION }
            }
            if (candidateIdx < 0) {
                return Result.failure(IllegalStateException("所有 Agent 均已处于待确认状态"))
            }
            val target = currentList[candidateIdx]
            val template = CONFIRMATION_TEMPLATES[(tickCount + candidateIdx) % CONFIRMATION_TEMPLATES.size]
            val blocked = createBlockedAgentState(target, template)
            val nextList = currentList.toMutableList().apply { set(candidateIdx, blocked) }
            publishStateLocked(nextList)
            emitAlert(
                agent = blocked,
                type = SpatialAlertType.CONFIRMATION_REQUIRED,
                summary = "${blocked.name}（${blocked.spatialSlot.directionLabel}）触发待确认弹窗：${template.first}"
            )
            Result.success(blocked.id)
        }

    internal suspend fun stepOnceForTest() {
        advanceSimulationTick()
    }

    private suspend fun advanceSimulationTick() = mutex.withLock {
        tickCount += 1
        val currentList = _agentsFlow.value
        val activeWaitingCount = currentList.count { it.status == AgentStatus.WAITING_CONFIRMATION }
        var spawnedBlockerThisTick = false

        val nextList = currentList.mapIndexed { idx, agent ->
            when (agent.status) {
                AgentStatus.WAITING_CONFIRMATION -> {
                    val updatedPending = agent.pendingConfirmation?.let {
                        it.copy(waitingSeconds = it.waitingSeconds + 2)
                    }
                    if (tickCount % 8 == 0) {
                        emitAlert(
                            agent = agent,
                            type = SpatialAlertType.CONFIRMATION_REQUIRED,
                            summary = "${agent.name} 已在 ${agent.spatialSlot.directionLabel} 等待确认 ${updatedPending?.waitingSeconds ?: 0} 秒"
                        )
                    }
                    agent.copy(
                        pendingConfirmation = updatedPending,
                        totalBlockedSeconds = agent.totalBlockedSeconds + 2
                    )
                }

                AgentStatus.RUNNING -> {
                    val shouldTriggerConfirm = !spawnedBlockerThisTick &&
                        activeWaitingCount < 2 &&
                        ((tickCount + idx * 2) % 5 == 0) &&
                        agent.progress in 0.25f..0.84f

                    if (shouldTriggerConfirm) {
                        spawnedBlockerThisTick = true
                        val tpl = CONFIRMATION_TEMPLATES[(tickCount + idx) % CONFIRMATION_TEMPLATES.size]
                        val blocked = createBlockedAgentState(agent, tpl)
                        emitAlert(
                            agent = blocked,
                            type = SpatialAlertType.CONFIRMATION_REQUIRED,
                            summary = "${blocked.name}（${blocked.spatialSlot.directionLabel}）需要确认：${tpl.first}"
                        )
                        blocked
                    } else {
                        val nextProgress = (agent.progress + 0.09f).coerceAtMost(1.0f)
                        if (nextProgress >= 1.0f) {
                            val doneSteps = agent.steps.map { it.copy(state = StepState.COMPLETED) }
                            val doneAgent = agent.copy(
                                status = AgentStatus.COMPLETED,
                                progress = 1.0f,
                                currentStepIndex = doneSteps.lastIndex,
                                steps = doneSteps,
                                messages = (agent.messages + ChatMessage(
                                    id = nextId("msg"),
                                    sender = MessageSender.AGENT,
                                    content = "全部构建与回归验证步骤已通过，产物已就绪。",
                                    timestampLabel = nowTimeLabel()
                                )).takeLast(18)
                            )
                            emitAlert(
                                agent = doneAgent,
                                type = SpatialAlertType.TASK_COMPLETED,
                                summary = "${doneAgent.name} 已完成当前任务流水线"
                            )
                            doneAgent
                        } else {
                            val mappedStep = ((nextProgress * agent.steps.size).toInt())
                                .coerceIn(0, agent.steps.lastIndex)
                            val stepped = agent.steps.mapIndexed { sIdx, st ->
                                when {
                                    sIdx < mappedStep -> st.copy(state = StepState.COMPLETED)
                                    sIdx == mappedStep -> st.copy(state = StepState.ACTIVE)
                                    else -> st.copy(state = StepState.PENDING)
                                }
                            }
                            val newMessages = if (mappedStep != agent.currentStepIndex) {
                                (agent.messages + ChatMessage(
                                    id = nextId("msg"),
                                    sender = MessageSender.TOOL,
                                    content = "推进至步骤 [${mappedStep + 1}/${stepped.size}]：${stepped[mappedStep].title}",
                                    timestampLabel = nowTimeLabel()
                                )).takeLast(18)
                            } else {
                                agent.messages
                            }
                            agent.copy(
                                progress = nextProgress,
                                currentStepIndex = mappedStep,
                                steps = stepped,
                                messages = newMessages
                            )
                        }
                    }
                }

                AgentStatus.COMPLETED -> {
                    if ((tickCount + idx) % 9 == 0) {
                        val resetSteps = agent.steps.mapIndexed { sIdx, st ->
                            st.copy(state = if (sIdx == 0) StepState.ACTIVE else StepState.PENDING)
                        }
                        agent.copy(
                            status = AgentStatus.RUNNING,
                            progress = 0.16f,
                            currentStepIndex = 0,
                            steps = resetSteps,
                            messages = (agent.messages + ChatMessage(
                                id = nextId("msg"),
                                sender = MessageSender.AGENT,
                                content = "已自动拉取队列下一项迭代子任务，开始增量验证。",
                                timestampLabel = nowTimeLabel()
                            )).takeLast(18)
                        )
                    } else {
                        agent
                    }
                }

                AgentStatus.FAILED -> {
                    if ((tickCount + idx) % 10 == 0) {
                        val tpl = CONFIRMATION_TEMPLATES[2]
                        val blocked = createBlockedAgentState(agent.copy(progress = 0.42f), tpl)
                        emitAlert(
                            agent = blocked,
                            type = SpatialAlertType.CONFIRMATION_REQUIRED,
                            summary = "${blocked.name}（${blocked.spatialSlot.directionLabel}）请求重试授权：${tpl.first}"
                        )
                        blocked
                    } else {
                        agent
                    }
                }
            }
        }
        publishStateLocked(nextList)
    }

    private fun resolveConfirmationUnlocked(
        agentId: String,
        confirmationId: String,
        decision: ConfirmationDecision,
        source: DecisionSource,
        note: String?
    ): Result<Unit> {
        val currentList = _agentsFlow.value
        val idx = currentList.indexOfFirst { it.id == agentId }
        if (idx < 0) return Result.failure(IllegalArgumentException("未找到 Agent"))
        val agent = currentList[idx]
        val pending = agent.pendingConfirmation ?: return Result.failure(IllegalStateException("无待确认项"))
        if (pending.id != confirmationId) return Result.failure(IllegalStateException("确认ID不匹配"))

        resolvedConfirmationCount += 1
        val nextStepIdx = (agent.currentStepIndex + 1).coerceAtMost(agent.steps.lastIndex)
        val updatedSteps = agent.steps.mapIndexed { sIdx, st ->
            when {
                sIdx < nextStepIdx -> st.copy(state = StepState.COMPLETED)
                sIdx == nextStepIdx -> st.copy(state = StepState.ACTIVE)
                else -> st.copy(state = StepState.PENDING)
            }
        }
        val msgText = if (decision == ConfirmationDecision.APPROVE) {
            "【${source.labelZh} → 允许】语音放行 `${pending.commandPreview}`（指令：$note）"
        } else {
            "【${source.labelZh} → 拒绝】语音拦截 `${pending.commandPreview}`，改走无损回退分支"
        }
        val updatedAgent = agent.copy(
            status = AgentStatus.RUNNING,
            progress = (agent.progress + 0.2f).coerceAtMost(0.92f),
            currentStepIndex = nextStepIdx,
            steps = updatedSteps,
            pendingConfirmation = null,
            messages = (agent.messages + ChatMessage(
                id = nextId("msg"),
                sender = MessageSender.SYSTEM,
                content = msgText,
                timestampLabel = nowTimeLabel(),
                isVoiceOrigin = true
            )).takeLast(18)
        )
        val nextList = currentList.toMutableList().apply { set(idx, updatedAgent) }
        publishStateLocked(nextList)
        emitAlert(
            agent = updatedAgent,
            type = if (decision == ConfirmationDecision.APPROVE) SpatialAlertType.APPROVED else SpatialAlertType.REJECTED,
            summary = msgText
        )
        return Result.success(Unit)
    }

    private fun createBlockedAgentState(
        agent: AgentSession,
        template: Triple<String, String, Pair<String, RiskLevel>>
    ): AgentSession {
        val (title, command, impactAndRisk) = template
        val confirmation = PendingConfirmation(
            id = nextId("cfm"),
            agentId = agent.id,
            agentName = agent.name,
            projectName = agent.projectName,
            title = title,
            commandPreview = command,
            impactSummary = impactAndRisk.first,
            riskLevel = impactAndRisk.second,
            createdAtEpochMs = System.currentTimeMillis(),
            waitingSeconds = 0,
            directionLabel = agent.spatialSlot.directionLabel,
            azimuthDeg = agent.spatialSlot.azimuthDeg
        )
        val blockedSteps = agent.steps.mapIndexed { sIdx, st ->
            if (sIdx == agent.currentStepIndex) st.copy(state = StepState.BLOCKED) else st
        }
        return agent.copy(
            status = AgentStatus.WAITING_CONFIRMATION,
            steps = blockedSteps,
            pendingConfirmation = confirmation,
            messages = (agent.messages + ChatMessage(
                id = nextId("msg"),
                sender = MessageSender.TOOL,
                content = "⚠️ 阻塞待确认：$title (`$command`) — 请转头注视 ${agent.spatialSlot.directionLabel} 并捏合审批。",
                timestampLabel = nowTimeLabel()
            )).takeLast(18)
        )
    }

    private fun publishStateLocked(agents: List<AgentSession>) {
        _agentsFlow.value = agents
        _projectsFlow.value = groupIntoProjects(agents)
        _pendingConfirmationsFlow.value = extractConfirmations(agents)
        _metricsFlow.value = computeMetrics(agents, resolvedConfirmationCount)
    }

    private fun emitAlert(agent: AgentSession, type: SpatialAlertType, summary: String) {
        _spatialAlertsFlow.tryEmit(
            SpatialAlertEvent(
                eventId = nextId("evt"),
                agentId = agent.id,
                agentName = agent.name,
                alertType = type,
                spatialSlot = agent.spatialSlot,
                summary = summary,
                timestampMs = System.currentTimeMillis()
            )
        )
    }

    private fun nextId(prefix: String): String = "${prefix}_${idCounter.incrementAndGet()}"

    private fun nowTimeLabel(): String =
        SimpleDateFormat("HH:mm:ss", Locale.US).format(Date())

    companion object {
        private val CONFIRMATION_TEMPLATES: List<Triple<String, String, Pair<String, RiskLevel>>> = listOf(
            Triple(
                "执行数据库索引迁移脚本",
                "psql -f migrations/202612_recreate_agent_index.sql",
                "将锁表重建 `agent_events` 索引（预计耗时 1.8s，影响本地测试库）" to RiskLevel.HIGH
            ),
            Triple(
                "清理旧版 NDK 缓存目录",
                "rm -rf app/.cxx/Debug build/intermediates/cxx",
                "释放 1.4 GB 构建缓存并重新生成 arm64-v8a 符号表" to RiskLevel.MEDIUM
            ),
            Triple(
                "写入 AndroidManifest 空间眼动权限",
                "patch AndroidManifest.xml +EYE_TRACKING +HAND_TRACKING",
                "向空间客户端声明 PICO OS 6 眼手联合追踪运行时权限" to RiskLevel.LOW
            ),
            Triple(
                "覆盖更新契约 Schema 快照",
                "./gradlew :core:contracts:updateGoldenWireSchema",
                "更新 4 个多 Agent 协作协议 JSON Schema 快照文件" to RiskLevel.MEDIUM
            )
        )

        private fun groupIntoProjects(agents: List<AgentSession>): List<AgentProjectGroup> {
            val meta = mapOf(
                "proj_persona_core" to ("Persona Core 引擎" to "多 Agent 编排内核与持久层"),
                "proj_spacepro_xr" to ("SpacePro 空间客户端" to "PICO OS 6 多窗口与 3D 交互"),
                "proj_qa_guard" to ("Automated QA 守护线" to "端到端回归测试与安全审计")
            )
            return agents.groupBy { it.projectId }.map { (projId, list) ->
                val (name, sub) = meta[projId] ?: (projId to "工程分组")
                AgentProjectGroup(
                    id = projId,
                    name = name,
                    subtitle = sub,
                    agents = list
                )
            }
        }

        private fun extractConfirmations(agents: List<AgentSession>): List<PendingConfirmation> =
            agents.mapNotNull { it.pendingConfirmation }
                .sortedByDescending { it.waitingSeconds }

        private fun computeMetrics(
            agents: List<AgentSession>,
            resolvedConfirmations: Int
        ): CockpitMetrics = CockpitMetrics(
            totalAgents = agents.size,
            runningCount = agents.count { it.status == AgentStatus.RUNNING },
            waitingCount = agents.count { it.status == AgentStatus.WAITING_CONFIRMATION },
            completedCount = agents.count { it.status == AgentStatus.COMPLETED },
            failedCount = agents.count { it.status == AgentStatus.FAILED },
            resolvedConfirmations = resolvedConfirmations,
            savedWaitMinutesEstimate = resolvedConfirmations * 25
        )

        private fun buildInitialAgents(): List<AgentSession> {
            val slotLeftFar = SpatialSlot(0, -52f, 0.14f, 1.35f, "左前 -52°")
            val slotLeftMid = SpatialSlot(1, -26f, 0.20f, 1.40f, "左偏 -26°")
            val slotCenter = SpatialSlot(2, 0f, 0.24f, 1.44f, "正前方 0°")
            val slotRightMid = SpatialSlot(3, 26f, 0.20f, 1.40f, "右偏 +26°")
            val slotRightFar = SpatialSlot(4, 52f, 0.14f, 1.35f, "右前 +52°")

            val initialBlockedConfirm = PendingConfirmation(
                id = "cfm_init_1",
                agentId = "agent_cipher_db",
                agentName = "Cipher-DB",
                projectName = "Persona Core 引擎",
                title = "执行会话分表迁移并清理孤儿锁",
                commandPreview = "psql -f migrations/042_partition_collab_runs.sql",
                impactSummary = "将在本地开发库重建 `collab_runs` 分区索引，需人工确认放行",
                riskLevel = RiskLevel.HIGH,
                createdAtEpochMs = System.currentTimeMillis() - 18_000L,
                waitingSeconds = 18,
                directionLabel = slotRightMid.directionLabel,
                azimuthDeg = slotRightMid.azimuthDeg
            )

            return listOf(
                AgentSession(
                    id = "agent_atlas_api",
                    name = "Atlas-API",
                    roleTag = "Go 协议重构",
                    projectId = "proj_persona_core",
                    projectName = "Persona Core 引擎",
                    status = AgentStatus.RUNNING,
                    progress = 0.45f,
                    currentStepIndex = 1,
                    steps = listOf(
                        AgentStep(0, "解析 Collab Wire Schema", "校验多 Agent 状态机契约", StepState.COMPLETED),
                        AgentStep(1, "生成增量事件流编码器", "编写流式状态同步适配器", StepState.ACTIVE),
                        AgentStep(2, "运行并发竞态单元测试", "go test -race ./...", StepState.PENDING),
                        AgentStep(3, "输出变更摘要报告", "汇总 API 兼容性结果", StepState.PENDING)
                    ),
                    messages = listOf(
                        ChatMessage("m1", MessageSender.USER, "重构多 Agent 状态流接口并补齐竞态测试。", "10:12:04"),
                        ChatMessage("m2", MessageSender.AGENT, "已完成 Schema 校验，正在生成事件流编码器。", "10:12:19")
                    ),
                    pendingConfirmation = null,
                    spatialSlot = slotLeftFar
                ),
                AgentSession(
                    id = "agent_cipher_db",
                    name = "Cipher-DB",
                    roleTag = "存储迁移 Agent",
                    projectId = "proj_persona_core",
                    projectName = "Persona Core 引擎",
                    status = AgentStatus.WAITING_CONFIRMATION,
                    progress = 0.52f,
                    currentStepIndex = 1,
                    steps = listOf(
                        AgentStep(0, "扫描慢查询与死锁日志", "定位高并发写入瓶颈", StepState.COMPLETED),
                        AgentStep(1, "执行分表迁移 SQL（待确认）", "等待指挥官放行 DDL 变更", StepState.BLOCKED),
                        AgentStep(2, "回放基准压测数据集", "验证 P99 延迟下降幅度", StepState.PENDING),
                        AgentStep(3, "归档迁移审计记录", "生成回滚快照", StepState.PENDING)
                    ),
                    messages = listOf(
                        ChatMessage("m3", MessageSender.USER, "优化会话表写入延迟并准备迁移脚本。", "10:11:30"),
                        ChatMessage("m4", MessageSender.TOOL, "⚠️ 检测到高风险 DDL 语句，已在右偏 +26° 触发空间音频提示，请转头注视并捏合确认。", "10:12:35")
                    ),
                    pendingConfirmation = initialBlockedConfirm,
                    spatialSlot = slotRightMid,
                    totalBlockedSeconds = 18
                ),
                AgentSession(
                    id = "agent_nova_xr",
                    name = "Nova-XR",
                    roleTag = "Spatial UI 构建",
                    projectId = "proj_spacepro_xr",
                    projectName = "SpacePro 空间客户端",
                    status = AgentStatus.RUNNING,
                    progress = 0.68f,
                    currentStepIndex = 2,
                    steps = listOf(
                        AgentStep(0, "声明多窗口 WindowContainer", "配置 Planar 与 Volumetric 容器", StepState.COMPLETED),
                        AgentStep(1, "绑定 3D 状态光球材质", "接入 PBR 发光材质与点光源", StepState.COMPLETED),
                        AgentStep(2, "联调 HRTF 空间方位提示音", "挂载 ObjectAudioComponent", StepState.ACTIVE),
                        AgentStep(3, "打包 arm64 Debug APK", "./gradlew assembleDebug", StepState.PENDING)
                    ),
                    messages = listOf(
                        ChatMessage("m5", MessageSender.USER, "把每个 Agent 的确认提示音绑到对应 3D 方位光球上。", "10:10:50"),
                        ChatMessage("m6", MessageSender.AGENT, "已完成 5 路空间声源挂载，正在校准距离平方反比衰减曲线。", "10:12:28")
                    ),
                    pendingConfirmation = null,
                    spatialSlot = slotCenter
                ),
                AgentSession(
                    id = "agent_lyric_voice",
                    name = "Lyric-Voice",
                    roleTag = "语音交互联调",
                    projectId = "proj_spacepro_xr",
                    projectName = "SpacePro 空间客户端",
                    status = AgentStatus.COMPLETED,
                    progress = 1.0f,
                    currentStepIndex = 2,
                    steps = listOf(
                        AgentStep(0, "封装语音识别与指令路由", "支持定向投递至注视 Agent", StepState.COMPLETED),
                        AgentStep(1, "注入模拟器快捷指令降级", "无麦克风环境可一键模拟语音", StepState.COMPLETED),
                        AgentStep(2, "完成闭环验收", "端到端指令延迟 < 120ms", StepState.COMPLETED)
                    ),
                    messages = listOf(
                        ChatMessage("m7", MessageSender.AGENT, "语音胶囊与注视目标定向投递已全部就绪。", "10:11:55")
                    ),
                    pendingConfirmation = null,
                    spatialSlot = slotLeftMid
                ),
                AgentSession(
                    id = "agent_sentinel_qa",
                    name = "Sentinel-QA",
                    roleTag = "安全回归哨兵",
                    projectId = "proj_qa_guard",
                    projectName = "Automated QA 守护线",
                    status = AgentStatus.FAILED,
                    progress = 0.38f,
                    currentStepIndex = 1,
                    steps = listOf(
                        AgentStep(0, "静态扫描硬编码凭据与令牌", "0 敏感信息泄漏", StepState.COMPLETED),
                        AgentStep(1, "沙箱端口冒烟测试异常", "检测到本地 Mock 端口占用冲突", StepState.FAILED),
                        AgentStep(2, "自动切换随机空闲端口重试", "等待指令或自动恢复", StepState.PENDING)
                    ),
                    messages = listOf(
                        ChatMessage("m8", MessageSender.TOOL, "❌ 本地冒烟端口 18080 被占用，等待语音指令切换动态端口或自动恢复。", "10:12:12")
                    ),
                    pendingConfirmation = null,
                    spatialSlot = slotRightFar
                )
            )
        }
    }
}
