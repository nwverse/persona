import CoreGraphics
import Foundation
import SwiftUI

// Tokens for the iOS Show Touches screen-recording overlay (Settings › About › Developing Persona).
// Kept in Shared/Design so every design constant stays outside UIKit/SwiftUI views (`TokenRatchetTests`).

nonisolated extension Theme {
    enum TouchOverlay {
        // MARK: Geometry

        /// Outer diameter of the fingertip touch indicator at rest.
        static let dotDiameter: CGFloat = 40
        /// Contrasting outer halo stroke width so the ring remains crisp over accent-colored buttons.
        static let haloStrokeWidth: CGFloat = 2
        /// Primary ring stroke width drawn inside the halo.
        static let ringStrokeWidth: CGFloat = 2.5
        /// Pinpoint dot at the exact touch center.
        static let centerDotDiameter: CGFloat = 6
        /// Maximum width of the swipe trail right behind the fingertip.
        static let trailMaxWidth: CGFloat = 12
        /// Taper ratio at the oldest end of the swipe trail.
        static let trailTailWidthScale: CGFloat = 0.25
        /// Fixed number of opacity/width bands used to render a smooth tapered trail without per-frame layer churn.
        static let trailBands = 6
        /// Drop shadow blur radius for legibility over bright backgrounds.
        static let shadowRadius: CGFloat = 6
        /// Drop shadow vertical offset.
        static let shadowOffsetY: CGFloat = 1

        // MARK: Motion & Sampling

        /// How long each swipe trail point remains visible before fading out completely.
        static let trailLifetime: TimeInterval = 0.28
        /// Fade-out duration after a finger lifts or is cancelled.
        static let fadeDuration: TimeInterval = 0.22
        /// Press-in settle duration when a touch begins (skipped under Reduce Motion).
        static let pressDuration: TimeInterval = 0.10
        /// Initial touch indicator scale on touch-down before settling to `1.0`.
        static let pressInitialScale: CGFloat = 1.18
        /// Ending touch indicator scale at the completion of release fade-out.
        static let releaseFinalScale: CGFloat = 0.84
        /// Maximum number of retained trail points per active finger (bounded memory, P11).
        static let maxTrailPoints = 24
        /// Minimum finger travel in points before appending a new trail sample.
        static let minSampleDistance: CGFloat = 2
        /// Safety timeout to expire an active touch if the system drops both end and cancel callbacks.
        static let staleActiveTimeout: TimeInterval = 60

        // MARK: Opacities & Colors

        /// Translucent fill opacity in light appearance.
        static let lightFillOpacity: CGFloat = 0.28
        /// Translucent fill opacity in dark appearance.
        static let darkFillOpacity: CGFloat = 0.38
        /// Primary accent ring opacity.
        static let ringOpacity: CGFloat = 0.94
        /// Contrasting outer halo opacity.
        static let haloOpacity: CGFloat = 0.88
        /// Exact-center pinpoint dot opacity.
        static let centerDotOpacity: CGFloat = 0.96
        /// Peak swipe trail opacity right behind the fingertip.
        static let trailMaxOpacity: CGFloat = 0.55
        /// Drop shadow opacity behind the indicator ring.
        static let shadowOpacity: Float = 0.28
        /// Minimum segment opacity worth drawing.
        static let minimumVisibleOpacity: Double = 0.01

        /// Contrasting outer ring color (white stays legible over dark surfaces and accented buttons with its shadow).
        static let haloColor = Color.white
        /// Center pinpoint color.
        static let centerDotColor = Color.white
        /// Subtle shadow color behind the indicator ring.
        static let shadowColor = Color.black

        /// Preferred display-link frame rate range while touches or fade-outs are active.
        static let minimumFrameRate: Float = 30
        static let maximumFrameRate: Float = 120
        static let preferredFrameRate: Float = 60
    }
}
