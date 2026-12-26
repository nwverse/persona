# Organize records in a board

Choose Spaces when several items have the same properties. For a reading list, for
example, give books a status so you can group them by what to read next.
Start with a template if it already describes the records you need.

To keep a separate conversation about those books, use [Space Conversations](space-conversations.md).
A board organizes records. A conversation space carries its own chat and instructions.

[Templates](../../extensions/spaces/internal/templates) · [Board and progress examples](../../extensions/spaces/internal/ui/ui_test.go)

## Plan a trip

Start with the travel template in Spaces. Create a trip, then link plans and packing items
to it. Existing trips still work with dates alone. Ask Assistant “How much have I recorded
for my weekend away, and what have I still got to pack?” for a summary without changing
any records.

For a timed trip, ask “Show the itinerary for this trip. Use Paris time and allow 45 minutes
between plans.” After confirmation, open the trip in Spaces and choose **Itinerary**.
Setup adds optional time fields to the trip and plan forms throughout that space. Only the
chosen trip gets an itinerary. To hide it again, edit the trip and turn off **Show itinerary**,
or ask Assistant. Your dates and time fields stay available. Upgrading never runs setup.

### Read the itinerary

- **Days** groups plans by their local start date. Within each date, timed plans follow
  the actual departure order across zones. Open a row to edit the original plan.
- **Review** finds plans with no date, incomplete or invalid times, dates outside the trip,
  overlaps and short connections. Date-only plans appear in Days but cannot establish
  whether you have time for a connection.
- **Costs** adds the recorded prices in the space's own unit, including refunds and zero
  prices. The remaining budget subtracts that amount from the trip budget. A missing price
  stays on the list to fill in. Category totals use the same prices. There is no currency
  conversion. Trips with different budget and cost units need matching units before setup.
- **Packing** counts each linked item once. Only checked items count as packed. Check or
  uncheck one on the page, or open it to change the item itself.

### Set local times

For a London to Paris train, enter the date, `08:30` and `Europe/London` at the start,
then `12:00` and `Europe/Paris` at the end. The journey takes 2 hours and 30 minutes
when Paris is an hour ahead. A lunch at 12:20 in Paris would leave just 20 minutes.
An omitted start zone uses the trip zone. The end uses the start zone and date unless
you specify another. Enter an end date for an overnight trip or a date-line crossing.
Use **Allow overlap** for a hotel stay that should leave the day free.

Both local clocks must resolve to a real instant. If a clock repeats, specify the offset
for that occurrence, such as `01:30-04:00`. A time skipped when the clocks advance needs
another time. An end at or before the start is flagged. Spaces never guesses the next day.

Each timed start is checked against the latest finish of earlier nonparallel plans.
One start counts at most once. A negative gap is an overlap. A gap from zero up to,
but excluding, your chosen minimum is a short connection. Setting the minimum to zero
keeps the overlap checks. The minimum does not estimate travel time between addresses.

### Move or export dates

Choose **Change dates**, enter a new departure day and preview the result. Review the
dates and any new conflicts before saving. The trip boundaries and each dated plan move
by the same number of calendar days. Local times stay fixed, so elapsed time can change
across daylight saving transitions. Undated entries and packing stay where they were.
Resolve invalid times before moving. Use **Undo date change** on the returned page to go
back. If the trip has changed since the preview or save, review it again.

Only the records in Spaces change. You still need to update actual reservations and any
external calendars yourself. To get calendar files, ask Assistant to export this trip.
Timed events use UTC and date-only plans become all-day events. Check the skipped count
for undated or invalid entries. Large exports are split into complete files. Titles and
places are included, so review the contents before sharing.

### Implementation

The [travel projection](../../extensions/spaces/internal/travel) reads the existing records
inside one Spaces storage callback. The page and Assistant use the same calculations.
No new storage location, service or client contract is needed. An incompatible or partial
field definition prevents setup without overwriting the owner's schema.

The [Assistant tools](../../extensions/spaces/internal/mcp/travel.go) return up to 20 rows
per report or preview. Keep the same revision when following `next_offset`. Calendar parts
are limited to 48 KiB. Each move guard covers the trip, linked plans and packing items,
their definitions and the proposed departure. The writer checks that guard inside the
storage update and rebuilds the changes from the stored dates. Changes to unrelated
trips do not invalidate the preview. Restoring dates requires the guard returned at save.
