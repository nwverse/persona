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
