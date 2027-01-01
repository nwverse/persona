#if os(iOS)
import CoreGraphics
import Foundation
import Testing
import UIKit
@testable import Persona

@Suite(.serialized) @MainActor
struct TouchOverlayTests {
    private static let fastConfig = TouchOverlayConfig(
        trailLifetime: 0.30,
        fadeDuration: 0.20,
        pressDuration: 0.10,
        pressInitialScale: 1.2,
        releaseFinalScale: 0.8,
        maxTrailPoints: 5,
        minSampleDistance: 4,
        staleActiveTimeout: 10
    )

    // MARK: - Preferences

    @Test func prefsDefaultOffAndPersistInIsolatedDefaults() throws {
        let suite = UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }

        #expect(!TouchOverlayPrefs.defaultEnabled)
        #expect(!TouchOverlayPrefs.isEnabled(defaults: defaults))

        TouchOverlayPrefs.setEnabled(true, defaults: defaults)
        #expect(TouchOverlayPrefs.isEnabled(defaults: defaults))

        TouchOverlayPrefs.setEnabled(false, defaults: defaults)
        #expect(!TouchOverlayPrefs.isEnabled(defaults: defaults))
    }

    @Test func devModeShowTouchesDefaultsOffPersistsAndGatesBehindDevMode() throws {
        let suite = UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }

        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let recorder = DevRecorder(store: DevStore(directory: dir))
        let dev = DevMode(recorder: recorder, defaults: defaults)

        #expect(!dev.isOn)
        #expect(!dev.showTouches)
        #expect(!dev.showTouchesInUse)

        // Persisting showTouches while Developing Persona is off keeps it inactive until Developing Persona is enabled.
        dev.setShowTouches(true)
        #expect(dev.showTouches)
        #expect(!dev.showTouchesInUse)
        #expect(TouchOverlayPrefs.isEnabled(defaults: defaults))

        dev.setOn(true)
        #expect(dev.isOn)
        #expect(dev.showTouchesInUse)

        // Re-creating DevMode from the same defaults restores the persisted Show Touches choice.
        let reloaded = DevMode(recorder: recorder, defaults: defaults)
        #expect(reloaded.isOn)
        #expect(reloaded.showTouches)
        #expect(reloaded.showTouchesInUse)

        dev.setShowTouches(false)
        #expect(!dev.showTouches)
        #expect(!dev.showTouchesInUse)
        #expect(!TouchOverlayPrefs.isEnabled(defaults: defaults))

        dev.setShowTouches(true)
        #expect(dev.showTouchesInUse)
        dev.setOn(false)
        #expect(!dev.isOn)
        #expect(!dev.showTouchesInUse)
    }

    // MARK: - Pure State Machine

    @Test func singleTouchBeganMovedEndedFadesAndReturnsToIdle() {
        var engine = TouchOverlayEngine(config: Self.fastConfig)
        let touch = TouchOverlayID(rawValue: 1)
        let window = TouchOverlayWindowID(rawValue: 100)

        #expect(engine.isIdle)

        engine.begin(id: touch, windowID: window, at: CGPoint(x: 10, y: 20), now: 1.0)
        #expect(!engine.isIdle)
        #expect(engine.activeCount == 1)

        let initial = engine.renderStates(at: 1.0)
        #expect(initial.count == 1)
        #expect(initial[0].location == CGPoint(x: 10, y: 20))
        #expect(initial[0].opacity == 1)
        #expect(initial[0].scale > 1)
        #expect(initial[0].trailSegments.isEmpty)

        // After press settles and finger moves across multiple points, trail segments appear.
        engine.move(id: touch, at: CGPoint(x: 30, y: 20), now: 1.10)
        engine.move(id: touch, at: CGPoint(x: 60, y: 20), now: 1.15)
        let dragged = engine.renderStates(at: 1.15)
        #expect(dragged.count == 1)
        #expect(dragged[0].location == CGPoint(x: 60, y: 20))
        #expect(dragged[0].scale == 1)
        #expect(dragged[0].trailSegments.count == 2)

        // Lift starts fade-out; halfway through, opacity is strictly between 0 and 1.
        engine.end(id: touch, at: CGPoint(x: 70, y: 20), now: 1.20)
        #expect(engine.activeCount == 0)
        #expect(engine.trackCount == 1)

        let midFade = engine.renderStates(at: 1.30)
        #expect(midFade.count == 1)
        #expect(midFade[0].isEnding)
        #expect(midFade[0].opacity > 0 && midFade[0].opacity < 1)
        #expect(midFade[0].scale < 1)

        // Once fade duration elapses, prune clears the track completely.
        engine.prune(now: 1.45)
        #expect(engine.isIdle)
        #expect(engine.renderStates(at: 1.45).isEmpty)
    }

    @Test func multiTouchTracksIndependentlyThroughStaggeredRelease() {
        var engine = TouchOverlayEngine(config: Self.fastConfig)
        let first = TouchOverlayID(rawValue: 1)
        let second = TouchOverlayID(rawValue: 2)
        let window = TouchOverlayWindowID(rawValue: 100)

        engine.begin(id: first, windowID: window, at: CGPoint(x: 20, y: 40), now: 0.0)
        engine.begin(id: second, windowID: window, at: CGPoint(x: 200, y: 40), now: 0.05)
        #expect(engine.activeCount == 2)
        #expect(engine.trackCount == 2)

        engine.move(id: first, at: CGPoint(x: 40, y: 40), now: 0.10)
        engine.move(id: second, at: CGPoint(x: 180, y: 60), now: 0.10)

        // Finger 1 lifts while finger 2 continues moving.
        engine.end(id: first, at: CGPoint(x: 50, y: 40), now: 0.15)
        engine.move(id: second, at: CGPoint(x: 160, y: 80), now: 0.25)

        // Finger 1 finishes fading out while finger 2 stays active.
        engine.prune(now: 0.40)
        #expect(engine.activeCount == 1)
        #expect(engine.trackCount == 1)
        let states = engine.renderStates(at: 0.40)
        #expect(states.map(\.id) == [second])
        #expect(states[0].location == CGPoint(x: 160, y: 80))

        // Lifting finger 2 and advancing past fade returns to idle.
        engine.end(id: second, at: nil, now: 0.45)
        engine.prune(now: 0.70)
        #expect(engine.isIdle)
    }

    @Test func trailCoalescesShortMovesCapsLengthAndExpiresByAge() {
        var engine = TouchOverlayEngine(config: Self.fastConfig)
        let touch = TouchOverlayID(rawValue: 7)
        let window = TouchOverlayWindowID(rawValue: 100)

        engine.begin(id: touch, windowID: window, at: CGPoint(x: 0, y: 0), now: 0.0)
        // Movement below minSampleDistance (4 pt) updates live location without adding a redundant trail sample.
        engine.move(id: touch, at: CGPoint(x: 1, y: 1), now: 0.01)
        #expect(engine.tracks[touch]?.trail.count == 1)
        #expect(engine.tracks[touch]?.location == CGPoint(x: 1, y: 1))

        // Append more samples than maxTrailPoints (5): retention stays capped at 5.
        for step in 1...10 {
            engine.move(id: touch, at: CGPoint(x: CGFloat(step * 10), y: 0), now: Double(step) * 0.02)
        }
        #expect(engine.tracks[touch]?.trail.count == Self.fastConfig.maxTrailPoints)

        // After trailLifetime elapses while finger stays still, trail samples expire while the dot stays visible.
        engine.prune(now: 1.0)
        #expect(engine.activeCount == 1)
        #expect(engine.tracks[touch]?.trail.isEmpty == true)
        let states = engine.renderStates(at: 1.0)
        #expect(states.count == 1)
        #expect(states[0].trailSegments.isEmpty)
    }

    @Test func cancelWindowStaleExpiryClearTrailsAndRemoveAllPreventOrphans() {
        var engine = TouchOverlayEngine(config: Self.fastConfig)
        let t1 = TouchOverlayID(rawValue: 1)
        let t2 = TouchOverlayID(rawValue: 2)
        let mainWindow = TouchOverlayWindowID(rawValue: 10)
        let sheetWindow = TouchOverlayWindowID(rawValue: 20)

        engine.begin(id: t1, windowID: mainWindow, at: CGPoint(x: 10, y: 10), now: 0.0)
        engine.begin(id: t2, windowID: sheetWindow, at: CGPoint(x: 50, y: 50), now: 0.0)
        engine.move(id: t1, at: CGPoint(x: 30, y: 10), now: 0.05)

        // Hiding sheetWindow cancels only t2; t1 stays active.
        engine.cancelWindow(sheetWindow, now: 0.10)
        #expect(engine.tracks[t1]?.phase == .active)
        #expect(engine.tracks[t2]?.phase == .ending(endedAt: 0.10))

        // Bounds change (rotation / Duo fold-unfold) clears trails and drops ending tracks while keeping active dot.
        engine.clearTrails(now: 0.12)
        #expect(engine.trackCount == 1)
        #expect(engine.tracks[t1]?.trail.count == 1)
        #expect(engine.tracks[t2] == nil)

        // If the system never delivers end/cancel, staleActiveTimeout cleans up the orphan automatically.
        engine.prune(now: 10.2)
        #expect(engine.isIdle)

        // A live stationary long press kept alive via heartbeat does not expire past staleActiveTimeout.
        engine.begin(id: t1, windowID: mainWindow, at: CGPoint(x: 40, y: 80), now: 20.0)
        for step in 1...5 {
            let t = 20.0 + Double(step) * 5.0
            engine.heartbeat(id: t1, now: t)
            engine.prune(now: t)
            #expect(engine.activeCount == 1)
            #expect(engine.renderStates(at: t).count == 1)
        }

        // removeAll immediately wipes both active and ending tracks.
        engine.removeAll()
        #expect(engine.isIdle)
    }

    @Test func convertPointMapsSecondaryWindowCoordinatesThroughWindowBase() {
        let overlayWindow = TouchOverlayWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        let secondaryWindow = UIWindow(frame: CGRect(x: 40, y: 120, width: 200, height: 300))

        let converted = TouchOverlayController.convertPoint(
            CGPoint(x: 15, y: 25),
            from: secondaryWindow,
            to: overlayWindow
        )
        #expect(converted == CGPoint(x: 55, y: 145))

        let sameWindow = TouchOverlayController.convertPoint(
            CGPoint(x: 15, y: 25),
            from: overlayWindow,
            to: overlayWindow
        )
        #expect(sameWindow == CGPoint(x: 15, y: 25))
    }

    @Test func invalidPointsUnknownTouchesAndReduceMotionHandledSafely() {
        var engine = TouchOverlayEngine(config: Self.fastConfig)
        let touch = TouchOverlayID(rawValue: 9)
        let window = TouchOverlayWindowID(rawValue: 10)

        engine.begin(id: touch, windowID: window, at: CGPoint(x: CGFloat.nan, y: 10), now: 0)
        #expect(engine.isIdle)

        engine.move(id: touch, at: CGPoint(x: 10, y: 10), now: 0.1)
        engine.end(id: touch, at: CGPoint(x: 10, y: 10), now: 0.2)
        #expect(engine.isIdle)

        engine.begin(id: touch, windowID: window, at: CGPoint(x: 20, y: 20), now: 1.0)
        let pressedReduced = engine.renderStates(at: 1.0, reduceMotion: true)
        #expect(pressedReduced.count == 1)
        #expect(pressedReduced[0].scale == 1)

        engine.end(id: touch, at: nil, now: 1.1)
        let fadingReduced = engine.renderStates(at: 1.2, reduceMotion: true)
        #expect(fadingReduced.count == 1)
        #expect(fadingReduced[0].scale == 1)
    }

    // MARK: - Controller, Window, Watcher & Canvas

    @Test func controllerStartsDisabledAndCleansUpWatchersOnDisable() throws {
        let suite = UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }

        let controller = TouchOverlayController(defaults: defaults, config: Self.fastConfig)
        let hostWindow = UIWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        hostWindow.isHidden = false

        // Default off: syncFromDefaults does nothing, watch() does nothing, no watcher or display link exists.
        controller.syncFromDefaults()
        controller.watch(hostWindow)
        #expect(!controller.isEnabled)
        #expect(controller.watchedWindowCount == 0)
        #expect(controller.activeOverlayWindowCount == 0)
        #expect(!controller.isAnimating)
        #expect(!controller.isWatcherAttached(to: hostWindow))

        // Enabling attaches passive watcher to hostWindow, but never to TouchOverlayWindow.
        controller.setEnabled(true)
        controller.watch(hostWindow)
        let overlayWindow = TouchOverlayWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        overlayWindow.isHidden = false
        controller.watch(overlayWindow)

        #expect(controller.isEnabled)
        #expect(controller.isWatcherAttached(to: hostWindow))
        #expect(!controller.isWatcherAttached(to: overlayWindow))

        let watcher = try #require(hostWindow.gestureRecognizers?.compactMap { $0 as? TouchOverlayWatcher }.first)
        #expect(!watcher.cancelsTouchesInView)
        #expect(!watcher.delaysTouchesBegan)
        #expect(!watcher.delaysTouchesEnded)
        #expect(!watcher.requiresExclusiveTouchType)
        let otherGesture = UIPanGestureRecognizer()
        #expect(!watcher.canPrevent(otherGesture))
        #expect(!watcher.canBePrevented(by: otherGesture))
        #expect(watcher.gestureRecognizer(watcher, shouldRecognizeSimultaneouslyWith: otherGesture))

        // Disabling removes all watchers and leaves zero active overlays or animation loops.
        controller.setEnabled(false)
        #expect(!controller.isEnabled)
        #expect(!controller.isWatcherAttached(to: hostWindow))
        #expect(controller.watchedWindowCount == 0)
        #expect(controller.activeOverlayWindowCount == 0)
        #expect(!controller.isAnimating)
    }

    @Test func overlayWindowIsNonInterceptingAndCanvasTracksLayersAndBounds() {
        var boundsChangedCount = 0
        let overlay = TouchOverlayWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 844)) {
            nil
        } onBoundsSizeChanged: {
            boundsChangedCount += 1
        }

        #expect(!overlay.isUserInteractionEnabled)
        #expect(!overlay.canBecomeKey)
        #expect(overlay.accessibilityElementsHidden)
        #expect(overlay.isHidden)
        #expect(overlay.windowLevel > .alert)
        #expect(overlay.hitTest(CGPoint(x: 100, y: 100), with: nil) == nil)

        let canvas = overlay.canvasView
        canvas.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        canvas.layoutSubviews()
        #expect(boundsChangedCount == 0)

        // Simulating rotation or Duo fold/unfold resize triggers trail cleanup callback.
        canvas.frame = CGRect(x: 0, y: 0, width: 844, height: 390)
        canvas.layoutSubviews()
        #expect(boundsChangedCount == 1)

        // Rendering two touches adds two node layers; clearing removes all of them cleanly.
        let states = [
            TouchOverlayRenderState(
                id: TouchOverlayID(rawValue: 1),
                location: CGPoint(x: 100, y: 120),
                opacity: 1,
                scale: 1,
                isEnding: false,
                trailSegments: [
                    TouchTrailSegment(start: CGPoint(x: 80, y: 120), end: CGPoint(x: 100, y: 120), opacity: 0.8, widthScale: 0.9)
                ]
            ),
            TouchOverlayRenderState(
                id: TouchOverlayID(rawValue: 2),
                location: CGPoint(x: 240, y: 200),
                opacity: 0.6,
                scale: 0.9,
                isEnding: true,
                trailSegments: []
            ),
        ]
        canvas.render(states)
        #expect(canvas.layer.sublayers?.count == 2)

        canvas.render([states[0]])
        #expect(canvas.layer.sublayers?.count == 1)

        canvas.clearAll()
        #expect((canvas.layer.sublayers ?? []).isEmpty)
    }
}
#endif
