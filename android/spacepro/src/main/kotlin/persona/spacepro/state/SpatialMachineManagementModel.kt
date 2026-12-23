package persona.spacepro.state

import persona.core.contracts.Machine
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.HerdrState
import persona.core.contracts.api.LauncherHealth
import persona.core.contracts.api.LauncherQuota
import persona.core.contracts.api.LauncherQuotaAnswer
import persona.core.contracts.api.QuotaPool
import persona.core.contracts.api.QuotaUsage
import persona.core.contracts.api.QuotaWindow
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import java.util.Locale
import kotlin.math.roundToInt

/** Notice kinds published by Wave 45 Native Machine Management actions. */
enum class SpatialMachineNoticeKind {
    Reconnecting,
    DeployStarted,
    Renamed,
    Removed,
    RemovedRestartRequired,
    HerdrStarted,
    QuotasRefreshed,
}

/** Classified error kinds for Wave 45 Native Machine Management actions. */
enum class SpatialMachineErrorKind {
    InvalidName,
    Forbidden,
    NotFound,
    DefaultMachine,
    LinkSwitchInProgress,
    Offline,
    Unsupported,
    Failed,
}

/** User-visible status or error feedback for a machine or global machine management action. */
data class SpatialMachineFeedback(
    val noticeKind: SpatialMachineNoticeKind? = null,
    val errorKind: SpatialMachineErrorKind? = null,
    val detail: String? = null,
    val isError: Boolean = errorKind != null,
)

/** Active inline rename draft bound to a single machine. */
data class SpatialMachineRenameDraft(
    val machineId: String,
    val draftName: String,
    val saving: Boolean = false,
    val errorKind: SpatialMachineErrorKind? = null,
    val errorDetail: String? = null,
)

/** Active 2-step remove confirmation bound to a single machine and monotonic token. */
data class SpatialMachineRemovePrompt(
    val machineId: String,
    val displayName: String,
    val confirmToken: Long,
    val removing: Boolean = false,
    val errorKind: SpatialMachineErrorKind? = null,
    val errorDetail: String? = null,
)

/** Per-launcher on-demand quota inspection state. */
data class SpatialLauncherQuotaState(
    val loading: Boolean = false,
    val answer: LauncherQuotaAnswer? = null,
    val error: String? = null,
)

/** Per-machine management, Herdr runtime, launcher roster, and quota state. */
data class SpatialMachineDetailManagementState(
    val herdr: HerdrState? = null,
    val herdrLoading: Boolean = false,
    val herdrStarting: Boolean = false,
    val herdrUnsupported: Boolean = false,
    val herdrError: String? = null,
    val launchers: List<AgentLauncher> = emptyList(),
    val launchersLoaded: Boolean = false,
    val launchersLoading: Boolean = false,
    val launchersError: String? = null,
    val quotaByLauncher: Map<String, SpatialLauncherQuotaState> = emptyMap(),
    val reconnecting: Boolean = false,
    val deploying: Boolean = false,
    val removing: Boolean = false,
    val restartRequired: Boolean = false,
    val feedback: SpatialMachineFeedback? = null,
)

/** Hub-wide gateway quota summary state (`GET /api/v1/launchers/quotas`). */
data class SpatialGatewayQuotasState(
    val expanded: Boolean = false,
    val loading: Boolean = false,
    val loaded: Boolean = false,
    val unsupported: Boolean = false,
    val gateways: List<LauncherQuotaAnswer> = emptyList(),
    val error: String? = null,
)

/** Root Wave 45 Native Machine Management slice stored in [SpatialUiState]. */
data class SpatialMachineManagementState(
    val hubGeneration: Long = 0L,
    val byMachine: Map<String, SpatialMachineDetailManagementState> = emptyMap(),
    val renameDraft: SpatialMachineRenameDraft? = null,
    val removePrompt: SpatialMachineRemovePrompt? = null,
    val gatewayQuotas: SpatialGatewayQuotasState = SpatialGatewayQuotasState(),
    val globalFeedback: SpatialMachineFeedback? = null,
) {
    fun forMachine(machineId: String): SpatialMachineDetailManagementState =
        byMachine[machineId] ?: SpatialMachineDetailManagementState()
}

/** Normalized health severity bucket for an [AgentLauncher]'s [LauncherHealth]. */
enum class SpatialLauncherHealthCategory {
    Ok,
    Warning,
    Error,
    Unknown,
}

/** Known wire deploy stages from [Machine.deployPhase]. */
enum class SpatialDeployPhase {
    WaitingIdle,
    Transferring,
    Restarting,
    Confirming,
    Unknown,
}

/** Result of validating a user-entered computer name before calling `PUT /api/v1/machines/{id}/name`. */
sealed interface SpatialMachineRenameValidation {
    data class Valid(val normalizedName: String) : SpatialMachineRenameValidation
    data object Invalid : SpatialMachineRenameValidation
}

/**
 * Pure Kotlin domain helpers, feature gates, validation, error classification, quota formatting,
 * and Demo fixtures for Wave 45 Native Machine Management.
 */
object SpatialMachineManagementModel {
    const val FEATURE_MACHINE_RENAME = "machine_rename"
    const val FEATURE_MACHINE_REMOVE = "machine_remove"
    const val MAX_MACHINE_NAME_LENGTH = 40
    const val MAX_ERROR_DETAIL_CHARS = 180

    private val secretPattern = Regex(
        """(?i)(bearer\s+[a-z0-9._\-+/=]+|authorization\s*[:=]\s*\S+|token\s*[:=]\s*["']?[a-z0-9._\-+/=]{6,}["']?|sk-[a-z0-9_\-]{8,})""",
    )
    private val privateIpPattern = Regex(
        """\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})\b""",
    )

    fun canRename(isDemo: Boolean, hubFeatures: Set<String>): Boolean =
        isDemo || FEATURE_MACHINE_RENAME in hubFeatures

    fun canRemove(isDemo: Boolean, hubFeatures: Set<String>): Boolean =
        isDemo || FEATURE_MACHINE_REMOVE in hubFeatures

    /**
     * Validates a computer rename input per `docs/protocol/protocol.md` ("Renaming a computer"):
     * - Empty / whitespace-only string is valid and resets the computer's display name back to its ID.
     * - Otherwise must be single-line, contain no ISO control characters, and be at most 40 Unicode code points.
     */
    fun validateRenameInput(raw: String): SpatialMachineRenameValidation {
        if (raw.contains('\n') || raw.contains('\r')) return SpatialMachineRenameValidation.Invalid
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return SpatialMachineRenameValidation.Valid("")
        if (trimmed.any { it.isISOControl() }) return SpatialMachineRenameValidation.Invalid
        if (trimmed.codePointCount(0, trimmed.length) > MAX_MACHINE_NAME_LENGTH) {
            return SpatialMachineRenameValidation.Invalid
        }
        return SpatialMachineRenameValidation.Valid(trimmed)
    }

    fun codePointLength(text: String): Int =
        text.trim().let { if (it.isEmpty()) 0 else it.codePointCount(0, it.length) }

    fun canTriggerDeploy(machine: Machine, localDeploying: Boolean): Boolean =
        !machine.deploying && !localDeploying && machine.canDeploy != false

    fun deployPhaseOf(raw: String?): SpatialDeployPhase = when (raw?.trim()?.lowercase(Locale.ROOT)) {
        "waiting_idle" -> SpatialDeployPhase.WaitingIdle
        "transferring" -> SpatialDeployPhase.Transferring
        "restarting" -> SpatialDeployPhase.Restarting
        "confirming" -> SpatialDeployPhase.Confirming
        else -> SpatialDeployPhase.Unknown
    }

    fun launcherHealthCategory(health: LauncherHealth?): SpatialLauncherHealthCategory {
        val st = health?.state?.trim()?.lowercase(Locale.ROOT).orEmpty()
        return when (st) {
            "ok", "ready", "healthy" -> SpatialLauncherHealthCategory.Ok
            "degraded", "repairing", "cooldown", "partial" -> SpatialLauncherHealthCategory.Warning
            "blocked", "error", "failed", "unhealthy", "exhausted" -> SpatialLauncherHealthCategory.Error
            else -> SpatialLauncherHealthCategory.Unknown
        }
    }

    fun quotaRatio(window: QuotaWindow): Float? {
        val ratio = window.usedRatio?.takeIf(Double::isFinite)
            ?: run {
                val used = window.used?.takeIf(Double::isFinite)
                val limit = window.limit?.takeIf { it.isFinite() && it > 0.0 }
                if (used != null && limit != null) used / limit else null
            }
        return ratio?.coerceIn(0.0, 1.0)?.toFloat()
    }

    fun formatQuotaWindowAmount(window: QuotaWindow): String? {
        val used = window.used?.takeIf(Double::isFinite)
        val limit = window.limit?.takeIf { it.isFinite() && it > 0.0 }
        val unit = window.unit?.trim()?.lowercase(Locale.ROOT).orEmpty()
        if (used != null && limit != null) {
            return when (unit) {
                "usd" -> String.format(Locale.US, "$%.2f / $%.2f", used, limit)
                "percent" -> "${used.roundToInt().coerceIn(0, 100)}% / ${limit.roundToInt()}%"
                "tokens" -> "${formatCompactCount(used.toLong())} / ${formatCompactCount(limit.toLong())}"
                "requests" -> "${formatCompactCount(used.toLong())} / ${formatCompactCount(limit.toLong())} req"
                "credits" -> String.format(Locale.US, "%.1f / %.1f", used, limit)
                else -> "${formatCompactNumber(used)} / ${formatCompactNumber(limit)}"
            }
        }
        val ratio = window.usedRatio?.takeIf(Double::isFinite) ?: return null
        return "${(ratio.coerceIn(0.0, 1.0) * 100.0).roundToInt()}%"
    }

    fun formatCompactCount(count: Long): String {
        val abs = kotlin.math.abs(count)
        return when {
            abs >= 1_000_000_000L -> String.format(Locale.US, "%.1fB", count / 1_000_000_000.0)
            abs >= 1_000_000L -> String.format(Locale.US, "%.1fM", count / 1_000_000.0)
            abs >= 1_000L -> String.format(Locale.US, "%.1fK", count / 1_000.0)
            else -> count.toString()
        }
    }

    private fun formatCompactNumber(value: Double): String {
        val rounded = value.roundToInt().toDouble()
        return if (kotlin.math.abs(value - rounded) < 0.005) {
            formatCompactCount(value.toLong())
        } else {
            String.format(Locale.US, "%.1f", value)
        }
    }

    fun isUnsupportedRoute(error: Throwable): Boolean {
        if (error is UnsupportedOperationException) return true
        val hf = error as? HubFailure ?: return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }

    fun classifyFailure(error: Throwable, treat404AsNotFound: Boolean = true): Pair<SpatialMachineErrorKind, String?> {
        if (error is UnsupportedOperationException) {
            return SpatialMachineErrorKind.Unsupported to null
        }
        val hf = error as? HubFailure
        if (hf != null) {
            val code = hf.code?.trim()?.lowercase(Locale.ROOT).orEmpty()
            val detail = redactErrorText(hf.message)
            val kind = when {
                hf.kind == HubError.NoNetwork ||
                    hf.kind == HubError.Timeout ||
                    hf.kind == HubError.Unreachable ||
                    hf.kind == HubError.ConnectionRefused -> SpatialMachineErrorKind.Offline
                hf.status == 403 || code == "forbidden" -> SpatialMachineErrorKind.Forbidden
                hf.status == 400 && code == "invalid_name" -> SpatialMachineErrorKind.InvalidName
                hf.status == 409 && code == "default_machine" -> SpatialMachineErrorKind.DefaultMachine
                hf.status == 409 && code == "link_switch_in_progress" -> SpatialMachineErrorKind.LinkSwitchInProgress
                hf.status == 405 || hf.status == 501 -> SpatialMachineErrorKind.Unsupported
                hf.status == 404 -> if (treat404AsNotFound) SpatialMachineErrorKind.NotFound else SpatialMachineErrorKind.Unsupported
                hf.status == 503 && (code == "assistant_offline" || code == "member_unreachable") -> SpatialMachineErrorKind.Offline
                else -> SpatialMachineErrorKind.Failed
            }
            return kind to detail
        }
        return SpatialMachineErrorKind.Failed to redactErrorText(error.message)
    }

    fun redactErrorText(raw: String?): String? {
        val firstLine = raw?.lineSequence()?.firstOrNull { it.isNotBlank() }?.trim() ?: return null
        if (firstLine.isEmpty()) return null
        val cleaned = firstLine
            .replace(secretPattern, "[redacted]")
            .replace(privateIpPattern, "[private-host]")
            .replace(Regex("""\s+"""), " ")
            .trim()
        if (cleaned.isEmpty()) return null
        return if (cleaned.length > MAX_ERROR_DETAIL_CHARS) {
            cleaned.take(MAX_ERROR_DETAIL_CHARS - 1) + "…"
        } else {
            cleaned
        }
    }

    // ---- Stateful Demo Mode Fixtures ----

    fun demoHerdr(machine: Machine): HerdrState = when {
        !machine.online -> HerdrState(autostart = true, running = false, known = false)
        machine.id.contains("linux", ignoreCase = true) || machine.os?.contains("linux", ignoreCase = true) == true ->
            HerdrState(autostart = false, running = false, known = true)
        else -> HerdrState(autostart = true, running = true, known = true)
    }

    fun demoLaunchers(machine: Machine): List<AgentLauncher> {
        val isSecondary = machine.id.contains("linux", ignoreCase = true) ||
            machine.os?.contains("linux", ignoreCase = true) == true
        return buildList {
            add(
                AgentLauncher(
                    name = "claude",
                    displayName = "Claude Code",
                    model = "claude-sonnet-4-6",
                    agentType = "claude",
                    assistant = !isSecondary,
                    source = "managed",
                    health = LauncherHealth(
                        state = if (machine.online) "ok" else "degraded",
                        kind = if (machine.online) null else "offline",
                    ),
                ),
            )
            add(
                AgentLauncher(
                    name = "codex",
                    displayName = "Codex CLI",
                    model = "gpt-5.4",
                    agentType = "codex",
                    source = "path",
                    health = LauncherHealth(
                        state = if (isSecondary) "degraded" else "ok",
                        kind = if (isSecondary) "cli_outdated" else null,
                        error = if (isSecondary) "Update recommended for full tool streaming" else null,
                    ),
                ),
            )
            if (!isSecondary) {
                add(
                    AgentLauncher(
                        name = "gemini",
                        displayName = "Gemini CLI",
                        model = "gemini-2.5-pro",
                        agentType = "gemini",
                        source = "zshrc",
                        health = LauncherHealth(state = "ok"),
                    ),
                )
            }
        }
    }

    fun demoLauncherQuota(machineId: String, launcherName: String): LauncherQuotaAnswer = when (launcherName.lowercase(Locale.ROOT)) {
        "claude" -> LauncherQuotaAnswer(
            machine = machineId,
            checkedAt = "2026-12-23T17:00:00Z",
            quota = LauncherQuota(
                gateway = "anthropic-direct",
                gatewayName = "Anthropic API",
                keyName = "studio-team-primary",
                usage = listOf(
                    QuotaUsage(label = "Today", requests = 148, tokens = 1_420_000, costUsd = 4.82),
                ),
                budget = listOf(
                    QuotaWindow(label = "5-hour window", usedRatio = 0.34, used = 34.0, limit = 100.0, unit = "percent"),
                    QuotaWindow(label = "Monthly budget", usedRatio = 0.42, used = 84.0, limit = 200.0, unit = "usd"),
                ),
                pools = listOf(
                    QuotaPool(name = "Claude Pro Max", state = "available", detail = "Healthy capacity"),
                ),
            ),
        )
        "codex" -> LauncherQuotaAnswer(
            machine = machineId,
            checkedAt = "2026-12-23T17:00:00Z",
            quota = LauncherQuota(
                gateway = "openai-codex",
                gatewayName = "OpenAI Gateway",
                keyName = "codex-workspace",
                usage = listOf(
                    QuotaUsage(label = "Today", requests = 64, tokens = 580_000, costUsd = 2.15),
                ),
                budget = listOf(
                    QuotaWindow(label = "Weekly quota", usedRatio = 0.61, used = 61.0, limit = 100.0, unit = "percent"),
                ),
                pools = listOf(
                    QuotaPool(name = "Codex Plus", state = "ok"),
                ),
            ),
        )
        else -> LauncherQuotaAnswer(
            machine = machineId,
            checkedAt = "2026-12-23T17:00:00Z",
            unsupported = true,
        )
    }

    fun demoGatewayQuotas(machines: List<Machine>): List<LauncherQuotaAnswer> {
        val primaryId = machines.firstOrNull()?.id ?: "mac-studio"
        return listOf(
            demoLauncherQuota(primaryId, "claude"),
            demoLauncherQuota(primaryId, "codex"),
        )
    }
}
