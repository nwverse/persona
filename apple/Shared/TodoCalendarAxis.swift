import Foundation

// The time axis of a day or a few days (#27122, the web's #27121, docs/assistant/todos.md "Calendar"): each timed to-do
// on its own line, an hour as tall as its most lines, a run of empty hours one thin band, the moment's line between what
// is already due and what is still to come. Pure: `TodoCalendarTimeline` draws what it says and reads a finger's time
// back through it.

/// The axis's sizes, in points at the text size and zoom shown.
nonisolated struct CalendarAxisMetrics: Equatable, Sendable {
    /// An hour's least height (pinched, #18857), and the height of each hour of an opened band.
    var hour: Double
    /// From a line's top to the next one's.
    var step: Double
    /// Above an hour's first line and below its last.
    var pad: Double
    /// A run of empty hours.
    var band: Double
    /// What the moment's hour has more, and how far below the line before it the moment's line is at the least (the
    /// rest of `now` is above the line after it).
    var now: Double
    var nowAbove: Double
    /// At most this many lines an hour of a day: past it, one fewer and the pill that says how many more.
    var lines: Int
    /// Under the last hour.
    var tail: Double
}

/// Where everything is on the axis, from its top.
nonisolated struct CalendarAxis: Equatable, Sendable {
    /// An hour, or a run of empty hours folded into a band.
    nonisolated struct Part: Equatable, Sendable, Identifiable {
        var hours: Range<Int>
        var band: Bool
        var top: Double
        var height: Double
        var id: Int { hours.lowerBound }
        var bottom: Double { top + height }
    }

    nonisolated struct Line: Equatable, Sendable {
        var entry: CalendarEntry
        var top: Double
    }

    /// The pill in an hour of a day with more to-dos than `CalendarAxisMetrics.lines`: how many it hides, and whether
    /// one of them is overdue (it is red then).
    nonisolated struct More: Equatable, Sendable {
        var hour: Int
        var top: Double
        var count: Int
        var overdue: Bool
    }

    var parts: [Part] = []
    /// Each day's lines and pills, in the order of the days.
    var lines: [[Line]] = []
    var more: [[More]] = []
    /// The moment's line, while its day is shown.
    var now: Double?
    var height: Double = 0

    /// The part an hour is in.
    func part(hour: Int) -> Part? {
        parts.first { $0.hours.contains(hour) }
    }

    /// The part at `y`, nil past the last.
    func part(at y: Double) -> Part? {
        parts.first { y >= $0.top && y < $0.bottom }
    }

    /// Where a moment `minutes` into the day is: its place in its hour (or its band), as far down as it is into it.
    func y(_ minutes: Double) -> Double {
        let m = min(max(minutes, 0), 24 * 60)
        guard let part = parts.first(where: { m >= Double($0.hours.lowerBound * 60) && m < Double($0.hours.upperBound * 60) }) else {
            return parts.last?.bottom ?? 0
        }
        let span = Double(part.hours.count * 60)
        return part.top + (m - Double(part.hours.lowerBound * 60)) / span * part.height
    }

    /// The moment at `y`: as far into its hour (or its band) as `y` is down it; the day's start above the axis, its
    /// end below.
    func minutes(_ y: Double) -> Double {
        guard let first = parts.first, y > first.top else { return 0 }
        guard let part = part(at: y) else { return 24 * 60 }
        let span = Double(part.hours.count * 60)
        return Double(part.hours.lowerBound * 60) + (y - part.top) / part.height * span
    }
}

nonisolated extension TodoCalendar {
    /// The hour of the day `date` is in, 0 to 23: its minutes from the day's start (a day of a clock change runs on).
    static func hourSlot(_ date: Date, in day: Date, calendar: Calendar) -> Int {
        min(max(Int((minutes(date, in: day, calendar: calendar) / 60).rounded(.down)), 0), 23)
    }

    /// The axis of `days` (#27122): `todos`' timed lines and the phone's timed `events` (#18857, an hour one covers is
    /// not empty), the moment `now` when its day is shown, the hours opened from their band (`opened`) and those whose
    /// to-dos are all shown past the least (`whole`).
    ///
    /// An hour is as tall as the day shown with the most lines in it: `pad`, a `step` a line, `pad`, and `hour` at the
    /// least; the moment's hour `now` more. Lines stack in the drawing order; past `lines` in a day, one fewer and a
    /// pill. A run of hours with nothing in any day shown is one band, never the moment's hour. In its hour the
    /// moment's line is where it falls, moved only as far as the lines due before it (above) and after it (below) need.
    static func axis(days: [Date], todos: [CalendarEntry], events: [CalendarEntry] = [], now: Date,
                     opened: Set<Int> = [], whole: Set<Int> = [], metrics m: CalendarAxisMetrics,
                     calendar: Calendar) -> CalendarAxis {
        let today = days.firstIndex { calendar.isDate($0, inSameDayAs: now) }
        let nowHour = today.map { hourSlot(now, in: days[$0], calendar: calendar) }
        // each day's timed to-dos by hour, in the drawing order
        let byHour: [[[CalendarEntry]]] = days.map { day in
            var hours = Array(repeating: [CalendarEntry](), count: 24)
            for e in on(day, todos, calendar: calendar) where !e.allDay {
                hours[hourSlot(e.start, in: day, calendar: calendar)].append(e)
            }
            return hours
        }
        var busy = Array(repeating: false, count: 24)
        for day in days {
            for e in on(day, events, calendar: calendar) where !e.allDay {
                let start = max(minutes(e.start, in: day, calendar: calendar), 0)
                let end = min(minutes(e.end ?? e.start, in: day, calendar: calendar), 24 * 60)
                let first = min(Int((start / 60).rounded(.down)), 23)
                let last = max(first, min(Int((end / 60).rounded(.up)) - 1, 23))
                for h in first...last { busy[h] = true }
            }
        }
        func shown(_ n: Int, _ h: Int) -> Int { n > m.lines && !whole.contains(h) ? m.lines : n }
        let rows = (0..<24).map { h in byHour.map { shown($0[h].count, h) }.max() ?? 0 }

        var parts: [CalendarAxis.Part] = []
        var y = 0.0
        var h = 0
        func empty(_ h: Int) -> Bool { rows[h] == 0 && !busy[h] && h != nowHour && !opened.contains(h) }
        while h < 24 {
            if empty(h) {
                var end = h
                while end < 24 && empty(end) { end += 1 }
                parts.append(.init(hours: h..<end, band: true, top: y, height: m.band))
                y += m.band
                h = end
            } else {
                let height = max(m.hour, 2 * m.pad + m.step * Double(rows[h])) + (h == nowHour ? m.now : 0)
                parts.append(.init(hours: h..<(h + 1), band: false, top: y, height: height))
                y += height
                h += 1
            }
        }

        var nowY: Double?
        var lines: [[CalendarAxis.Line]] = []
        var more: [[CalendarAxis.More]] = []
        for (d, hours) in byHour.enumerated() {
            var mine: [CalendarAxis.Line] = []
            var pills: [CalendarAxis.More] = []
            for part in parts where !part.band {
                let hour = part.hours.lowerBound
                let all = hours[hour]
                let fits = all.count == shown(all.count, hour)
                let drawn = fits ? all : Array(all.prefix(m.lines - 1))
                let slots = drawn.count + (fits ? 0 : 1)
                // the moment's line in today's column, after the lines already due (one due this minute is)
                var split = slots
                var after = part.top
                if d == today, hour == nowHour {
                    split = drawn.filter { $0.start <= now }.count
                    let low = part.top + m.pad + m.step * Double(split) + m.nowAbove
                    let high = part.bottom - m.pad - m.step * Double(slots - split) - (m.now - m.nowAbove)
                    let falls = part.top + (minutes(now, in: days[d], calendar: calendar) - Double(hour * 60)) / 60 * part.height
                    let line = max(low, min(falls, high))
                    nowY = line
                    after = line + m.now - m.nowAbove - m.step * Double(split)
                }
                func top(_ i: Int) -> Double { i < split ? part.top + m.pad + m.step * Double(i) : after + m.step * Double(i) }
                for (i, e) in drawn.enumerated() { mine.append(.init(entry: e, top: top(i))) }
                if !fits {
                    let hidden = all.dropFirst(drawn.count)
                    pills.append(.init(hour: hour, top: top(drawn.count), count: hidden.count,
                                       overdue: hidden.contains { $0.overdue && !$0.done }))
                }
            }
            lines.append(mine)
            more.append(pills)
        }
        return CalendarAxis(parts: parts, lines: lines, more: more, now: nowY, height: y + m.tail)
    }
}
