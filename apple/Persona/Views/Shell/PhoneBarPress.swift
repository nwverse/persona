#if os(iOS)
import SwiftUI
import UIKit

/// The grid is inside a navigation controller and the drop target is outside it. Keep the gesture on their
/// common ancestor, not on a disappearing card. Convert actual UIKit bounds once at pickup, not every scroll frame.
struct PhoneBarPress: UIViewRepresentable {
    let bar: PhoneBarEditor
    let active: Bool

    func makeUIView(context: Context) -> Host { Host() }
    func updateUIView(_ host: Host, context: Context) {
        host.editor = bar
        host.press.isEnabled = active
        if host.press.state == .possible {
            host.press.minimumPressDuration = bar.editing ? Theme.PhoneChats.editHold : Theme.PhoneChats.hold
        }
    }

    static func dismantleUIView(_ host: Host, coordinator: ()) { host.detach() }

    final class Host: UIView, UIGestureRecognizerDelegate {
        weak var editor: PhoneBarEditor?
        lazy var press: UILongPressGestureRecognizer = {
            let gesture = UILongPressGestureRecognizer(target: self, action: #selector(held(_:)))
            gesture.delegate = self
            gesture.allowableMovement = Theme.Space.s
            gesture.cancelsTouchesInView = true
            return gesture
        }()

        override func didMoveToWindow() {
            super.didMoveToWindow()
            isUserInteractionEnabled = false
            if let window { window.addGestureRecognizer(press) }
            else { detach() }
        }

        func detach() {
            press.view?.removeGestureRecognizer(press)
            editor?.end(cancelled: true)
        }

        func gestureRecognizer(_ gestureRecognizer: UIGestureRecognizer, shouldReceive touch: UITouch) -> Bool {
            guard let editor, let window, window.rootViewController?.presentedViewController == nil,
                  touch.view?.window === window else { return false }
            let point = touch.location(in: self)
            guard bounds.contains(point) else { return false }
            return editor.prepare(at: point, in: self)
        }

        func gestureRecognizer(_ gestureRecognizer: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith other: UIGestureRecognizer) -> Bool {
            // The lifted source will leave the grid. Do not wait for SwiftUI's Button press to end.
            !(other is UIPanGestureRecognizer)
        }

        @objc private func held(_ gesture: UILongPressGestureRecognizer) {
            let point = gesture.location(in: self)
            switch gesture.state {
            case .began: editor?.begin(at: point)
            case .changed: editor?.move(to: point)
            case .ended:
                editor?.move(to: point)
                editor?.end(cancelled: false)
            case .cancelled, .failed: editor?.end(cancelled: true)
            default: break
            }
        }
    }
}

/// A non-interactive anchor. Scrolling, safe areas and navigation presentations can all move it after layout.
struct PhoneBarAnchor: UIViewRepresentable {
    let bar: PhoneBarEditor
    let id: String
    var inBar: Bool

    func makeUIView(context: Context) -> UIView {
        let view = UIView()
        view.isUserInteractionEnabled = false
        view.isAccessibilityElement = false
        return view
    }

    func updateUIView(_ view: UIView, context: Context) { bar.register(view, id: id, inBar: inBar) }
}
#endif
