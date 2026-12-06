package persona.core.domain

import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.parseTime
import kotlin.math.ceil

/**
 * What a logical conversation's undelivered input amounts to (#17436, web `lib/undelivered.ts`):
 * the one awaiting its receipt, how many wait, and the expired ones the owner has to act on.
 * Only inputs with a `reason`; kept and held messages say it alone.
 */
data class DeliverySummary(
    val head: UndeliveredMessage? = null,
    val waiting: Int = 0,
    val expired: List<UndeliveredMessage> = emptyList(),
) {
    val hasAny: Boolean get() = waiting > 0 || expired.isNotEmpty()
}

fun deliverySummary(list: List<UndeliveredMessage>?): DeliverySummary {
    if (list.isNullOrEmpty()) return DeliverySummary()
    var head: UndeliveredMessage? = null
    var waiting = 0
    val expired = mutableListOf<UndeliveredMessage>()
    for (message in list) {
        if (!message.hasDeliveryReason) continue
        if (message.isReceiptExpired) {
            expired += message
        } else {
            waiting++
            if (message.isAwaitingReceipt && head == null) head = message
        }
    }
    return DeliverySummary(head = head, waiting = waiting, expired = expired)
}

/** Whole seconds left until [deadline] (0 once past; null without a valid deadline). */
fun deliverySecondsLeft(deadline: String?, nowMillis: Long): Int? {
    val at = parseTime(deadline) ?: return null
    val remainingMillis = at.toEpochMilli() - nowMillis
    if (remainingMillis <= 0L) return 0
    return ceil(remainingMillis / 1000.0).toInt()
}
