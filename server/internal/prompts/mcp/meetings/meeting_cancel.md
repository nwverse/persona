Cancel a booking of the meeting bot (you, in the meeting), or skip one meeting of a booked series. Only when the owner asks. booking_id comes from meeting_bookings or meeting_upcoming (each meeting says the booking that covers it); when more than one booking could be meant, ask the owner which. scope meeting: that one meeting; a booking of one meeting is cancelled, and in a series the meeting event_id names (default its next) is skipped while the series goes on. scope series: the whole series. A wait for a meeting to start is stopped; a meeting the bot is already in goes on. status: cancelled (booking: what was cancelled), skipped (booking: with its next meeting after the skip), not_series (that booking covers one meeting, nothing was cancelled), refused (tell the owner the message; booking_changed: it changed since it was read, look again).{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["booking_id", "scope"],
  "properties": {
    "booking_id": {"type": "string", "description": "the booking, from meeting_bookings or meeting_upcoming"},
    "scope": {"type": "string", "enum": ["meeting", "series"], "description": "meeting: one meeting (skipped in a series); series: the whole series booking"},
    "event_id": {"type": "string", "description": "the meeting of a series to skip, from meeting_upcoming; default its next"}
  },
  "additionalProperties": false
}
```
