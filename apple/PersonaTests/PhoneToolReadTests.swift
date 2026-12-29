import CoreLocation
import EventKit
import Foundation
import MapKit
import Testing
@testable import Persona

/// What the phone's read tools say when there is less to read than the user has: an occurrence moved on its own, a
/// calendar that may only be added to, and a map search that did not run. None of it touches the user's data.
@MainActor
struct PhoneToolReadTests {
    /// An occurrence changed on its own, which only EventKit itself can make.
    private final class MovedOccurrence: EKEvent {
        override var isDetached: Bool { true }
    }

    // MARK: - Calendar

    @Test func anOccurrenceMovedOnItsOwnIsListed() {
        let store = EKEventStore()
        let nine = Date(timeIntervalSince1970: 1_800_000_000)
        func event(_ type: EKEvent.Type, day: Double, hour: Double = 0) -> EKEvent {
            let event = type.init(eventStore: store)
            event.startDate = nine.addingTimeInterval(day * 86_400 + hour * 3600)
            event.endDate = event.startDate.addingTimeInterval(1800)
            return event
        }
        // As EventKit gives a daily series whose second day moved five hours later: that day once, at its new time.
        let first = event(EKEvent.self, day: 0), third = event(EKEvent.self, day: 2)
        let moved = event(MovedOccurrence.self, day: 1, hour: 5)
        #expect(moved.isDetached)
        #expect(CalendarTool.listed([third, moved, first]) == [first, moved, third])
    }

    @Test func addEventsOnlyRefusesReadsAndSaysWhy() throws {
        let refusal = try #require(CalendarAccess.eventsRefusal(.limited, to: .read))
        #expect(refusal.kind == .denied)
        #expect(refusal.message.contains("Add Events Only") && refusal.message.contains("Full Access"))
        let told = ToolErrors.describe(refusal)
        #expect(told.contains("Permission denied") && told.contains("Settings"))
    }

    @Test func addEventsOnlyStillAdds() {
        #expect(CalendarAccess.eventsRefusal(.limited, to: .add) == nil)
    }

    @Test func theOtherCalendarAnswersStayAsTheyWere() {
        for use in [CalendarAccess.EventUse.read, .add] {
            #expect(CalendarAccess.eventsRefusal(.granted, to: use) == nil)
            #expect(CalendarAccess.eventsRefusal(.denied, to: use)?.kind == .denied)
            #expect(CalendarAccess.eventsRefusal(.notDetermined, to: use)?.kind == .denied)
            #expect(CalendarAccess.eventsRefusal(.unavailable, to: use)?.kind == .unavailable)
        }
    }

    /// "This and all later ones" from an occurrence that was changed on its own reaches later ones EventKit moves by the
    /// wrong amount: it is refused, and the card says the same instead of a scope the write does not have.
    @Test func laterOnesAreNeverChangedFromAnOccurrenceChangedOnItsOwn() throws {
        let moved = target(recurring: false, detached: true)
        let refusal = try #require(CalendarTool.spanRefusal(moved, future: true))
        #expect(refusal.kind == .invalidArgument)
        #expect(refusal.message.contains("span \"this\"") && refusal.message.contains("ordinary occurrence"))
        let conclusion = String(localized: "This occurrence was changed on its own, so later ones can't be changed or deleted from it. Nothing will be changed.")
        for card in [CalendarTool.changeSummary(moved, change: rename, future: true), CalendarTool.deleteSummary(moved, future: true)] {
            #expect(card.contains(conclusion) && !card.contains("Renamed"), "\(card)")
            #expect(!card.contains(String(localized: "This and all future occurrences")))
        }
    }

    @Test func theCardForAnOccurrenceChangedOnItsOwnSaysOnlyThatOne() {
        let moved = target(recurring: false, detached: true)
        #expect(CalendarTool.spanRefusal(moved, future: false) == nil)
        for card in [CalendarTool.changeSummary(moved, change: rename, future: false), CalendarTool.deleteSummary(moved, future: false)] {
            #expect(card.contains(String(localized: "Only this occurrence")), "\(card)")
        }
    }

    /// From an ordinary occurrence EventKit deletes the later ones that were moved, and leaves a change made on one alone.
    @Test func theCardSaysWhatHappensToLaterOccurrencesChangedOnTheirOwn() {
        let ordinary = target(recurring: true, detached: false)
        #expect(CalendarTool.spanRefusal(ordinary, future: true) == nil)
        let all = String(localized: "This and all future occurrences")
        let change = CalendarTool.changeSummary(ordinary, change: rename, future: true)
        #expect(change.contains(all) && change.contains(String(localized: "Later occurrences changed on their own keep those changes")))
        let delete = CalendarTool.deleteSummary(ordinary, future: true)
        #expect(delete.contains(all) && delete.contains(String(localized: "Later occurrences moved to another time are deleted too")))
        let single = CalendarTool.deleteSummary(target(recurring: false, detached: false), future: true)
        #expect(!single.contains(all), "an event that never repeats has no scope")
    }

    /// A write that can't be done as asked is refused before the card, not after the user allowed it.
    @Test func aRefusedWriteNeverAsksTheUser() async throws {
        var asked = 0
        let tool = PhoneTool(spec: ToolSpec(name: "phone_example", description: "", inputSchema: .object([:])), source: .calendar,
                             confirmation: { _ in "card" },
                             refusal: { $0["span"]?.string == "future" ? ToolFailure(.invalidArgument, "not from here") : nil },
                             run: { _ in [] })
        let refused = await tool.consent(.object(["span": .string("future")])) { _ in asked += 1; return true }
        #expect(refused?.contains("not from here") == true && asked == 0)
        let allowed = await tool.consent(.object([:])) { _ in asked += 1; return true }
        #expect(allowed == nil && asked == 1)
        let declined = await tool.consent(.object([:])) { _ in false }
        #expect(declined == "The user declined on the phone.")
        for name in ["phone_calendar_update_event", "phone_calendar_delete_event"] {
            let write = try #require(CalendarTool.tools.first { $0.spec.name == name })
            #expect(write.refusal != nil, "\(name) asks before it knows")
        }
    }

    private let rename = CalendarTool.EventChange(title: "Renamed")

    private func target(recurring: Bool, detached: Bool) -> CalendarTool.EventTarget {
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        return .init(title: "Demo", start: start, end: start.addingTimeInterval(1800), allDay: false, calendar: "Home", location: nil,
                     recurring: recurring, detached: detached)
    }

    // MARK: - Maps

    private func mapKit(_ code: MKError.Code, under: (any Error)? = nil) -> NSError {
        NSError(domain: MKErrorDomain, code: Int(code.rawValue), userInfo: under.map { [NSUnderlyingErrorKey: $0] } ?? [:])
    }

    @Test func onlyMapKitsNoSuchPlaceMeansNothingWasFound() {
        #expect(MapSearchFailure(mapKit(.placemarkNotFound)) == .nothing)
        #expect(MapSearchFailure(mapKit(.serverFailure)) == .network)
        #expect(MapSearchFailure(mapKit(.loadingThrottled)) == .throttled)
        #expect(MapSearchFailure(URLError(.notConnectedToInternet)) == .network)
        #expect(MapSearchFailure(mapKit(.unknown, under: URLError(.timedOut))) == .network)
        #expect(MapSearchFailure(mapKit(.placemarkNotFound, under: URLError(.notConnectedToInternet))) == .network)
        guard case .other = MapSearchFailure(mapKit(.unknown)) else {
            Issue.record("an unknown failure was named as something else")
            return
        }
    }

    @Test func aSearchThatDidNotRunNeverSaysNothingWasFound() {
        let nothing = MapSearchFailure.nothing.toolFailure(query: "Example Cafe").message
        #expect(nothing.contains("found nothing") && nothing.contains("Example Cafe"))
        for failure in [MapSearchFailure.network, .throttled, .other("Unknown.")] {
            let message = failure.toolFailure(query: "Example Cafe").message
            #expect(!message.contains("found nothing") && message.contains("does not mean the place doesn't exist"), "\(message)")
        }
    }

    /// Without a fix in the background with While Using, whatever Core Location said, the answer is "open Persona"; a
    /// real refusal stays a permission problem.
    @Test func aFailedFixIsToldApartFromARefusedPermission() {
        let denied = ToolFailure(.denied, "Location")
        var offered = 0
        let background = LocationTool.whileUsingRefusal(denied, level: .whileUsing, inFront: false) { offered += 1 }
        #expect((background as? ToolFailure)?.kind == .unavailable && offered == 1)
        #expect(ToolErrors.describe(background).contains("open Persona"))
        let refused = LocationTool.whileUsingRefusal(denied, level: .denied, inFront: true) { offered += 1 }
        #expect((refused as? ToolFailure)?.kind == .denied && offered == 1)
    }

    /// The nearby search takes the phone's place through `LocationTool.fix`, which words a failure as above.
    @Test func theNearbySearchTakesItsFixAsTheLocationToolDoes() throws {
        let file = URL(filePath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .appending(path: "Persona/PhoneTools/MapsTool.swift")
        let source = try String(contentsOf: file, encoding: .utf8)
        #expect(source.contains("LocationTool.fix()") && !source.contains("OneShotLocation.fetch"))
    }
}
