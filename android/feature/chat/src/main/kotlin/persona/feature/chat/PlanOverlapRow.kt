package persona.feature.chat

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.contracts.generated.PlanOverlapCertainty
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JNotice
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.navigation.HubLinks
import persona.core.navigation.HubPage
import persona.core.navigation.TodoDetailRoute

@Composable
internal fun PlanOverlapRow(controller: PlanPermissionController, index: Int, enabled: Boolean) {
    val task = controller.plan.tasks[index]
    val match = controller.overlaps.matches[index]
    val covered = task.coveredBy
    if (match == null && covered == null && task.skipped != true) return

    val title = (covered?.todoTitle ?: match?.todoTitle)?.takeIf(String::isNotBlank)
    val url = (covered?.todoUrl ?: match?.todoUrl)?.trim().orEmpty()
    val target = (covered?.todoId ?: match?.todoId)?.raw?.trim()?.takeIf(String::isNotEmpty)
        ?: localTaskId(url)
    val uri = LocalUriHandler.current
    val open: (() -> Unit)? = when {
        target != null -> { { controller.host.sheet.value = TaskSheet.Task(target) } }
        ChatLinks.webUrl(url) != null -> { { uri.openUri(url) } }
        else -> null
    }
    val selected = index in controller.overlaps.active
    val status = when {
        covered != null || match?.certainty == PlanOverlapCertainty.Confirmed -> R.string.chat_plan_overlap_covered
        match?.hardIdentity == true -> R.string.chat_plan_overlap_cannot_start
        selected -> R.string.chat_plan_overlap_separate
        else -> R.string.chat_plan_overlap_skipped
    }
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        JNotice(
            text = stringResource(status),
            title = title?.let { stringResource(R.string.chat_plan_overlap_match, it) },
            status = if (controller.overlaps.canChoose(index)) Status.NeedsYou else Status.Unknown,
            actionLabel = open?.let { stringResource(R.string.chat_tasks_open_task) },
            onAction = open,
            inlineAction = true,
            modifier = Modifier.testTag("plan-overlap-notice-$index"),
        )
        if (controller.overlaps.canChoose(index)) {
            val confirm = { controller.setOverlapAllowed(index, separate = !selected) }
            JButton(
                text = stringResource(if (selected) R.string.chat_plan_overlap_skip else R.string.chat_plan_overlap_allow),
                onClick = confirm,
                modifier = Modifier.testTag("plan-overlap-toggle-$index"),
                kind = JButtonKind.Secondary, size = JButtonSize.Medium, enabled = enabled,
            )
        }
    }
}

/** Only resolve local task routes here. The chat link handler knows which web addresses belong to paired hubs. */
private fun localTaskId(url: String): String? {
    val link = if (url.startsWith("/")) "persona://open$url" else url
    val screen = HubLinks.page(link, emptyList()) as? HubPage.Screen
    return (screen?.key as? TodoDetailRoute)?.todoId
}
