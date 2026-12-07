package persona.feature.assistant

import androidx.compose.runtime.Composable
import androidx.compose.ui.res.pluralStringResource
import persona.core.contracts.Session
import persona.core.domain.deliverySummary

/** Concise sidebar delivery line for a logical conversation holding undelivered input (#17436, web `SidebarRows`). */
@Composable
internal fun assistantDeliveryHint(session: Session): String? {
    val summary = deliverySummary(session.undelivered)
    return when {
        summary.expired.isNotEmpty() ->
            pluralStringResource(R.plurals.assistant_undelivered_expired, summary.expired.size, summary.expired.size)
        summary.waiting > 0 ->
            pluralStringResource(R.plurals.assistant_undelivered_waiting, summary.waiting, summary.waiting)
        else -> null
    }
}
