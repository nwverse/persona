package persona.core.contracts.api

import persona.core.contracts.generated.MeetingBookingID
import persona.core.contracts.generated.MeetingBookings
import persona.core.contracts.generated.MeetingRuleSet
import persona.core.contracts.generated.MeetingRuleSets
import persona.core.contracts.generated.MeetingsUpcoming

/**
 * The owner's auto-join rules and the meetings they booked (docs/protocol/protocol.md "Auto-join rules"), at every
 * meeting provider the hub has. The hub decides what a rule matches and books; a client reads and writes the rules
 * whole, lists the bookings whose source is a rule, and skips one.
 */
interface MeetingRulesSettings {
    /**
     * `GET /api/v1/meetings/rules`. Null when this hub has no rules to show here: one from before the route, no
     * provider that joins meetings now (`meetings_off`), or a device that is not the owner's own (`forbidden`).
     */
    suspend fun rules(): MeetingRuleSets?

    /** `PUT /api/v1/meetings/rules`: replaces the rules of [set]'s provider whole; answers them as the hub keeps them. */
    suspend fun setRules(set: MeetingRuleSet): MeetingRuleSet

    /** `GET /api/v1/meetings/bookings`: every booking, whoever made it. */
    suspend fun bookings(): MeetingBookings

    /** `POST /api/v1/meetings/bookings/{id}/skip`: that meeting is not joined, and no rule books it again. */
    suspend fun skip(id: MeetingBookingID)

    /** `GET /api/v1/meetings/upcoming?days=1`: here for whether each provider's calendar can be read. */
    suspend fun calendars(): MeetingsUpcoming
}
