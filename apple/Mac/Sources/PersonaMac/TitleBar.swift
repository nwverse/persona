import AppKit
import PersonaMacKit

/// Places a page in the window under the transparent title bar: below the traffic lights when they lie over it, and with
/// the title bar's strip on top, so that a press on a control there never drags the window.
@MainActor
final class PageTop {
    private let strip = TitleBarStrip()
    private let backdrop = CanvasView()
    private var top: NSLayoutConstraint?
    private var inset: CGFloat = 0

    /// Whether a control of the page is under a point of the window.
    var isControl: (NSPoint) -> Bool {
        get { strip.isControl }
        set { strip.isControl = newValue }
    }

    func place(_ view: NSView, in host: NSView) {
        host.subviews.forEach { $0.removeFromSuperview() }
        for each in [backdrop, view, strip] {
            each.translatesAutoresizingMaskIntoConstraints = false
            host.addSubview(each)
            NSLayoutConstraint.activate([
                each.leadingAnchor.constraint(equalTo: host.leadingAnchor),
                each.trailingAnchor.constraint(equalTo: host.trailingAnchor),
            ])
        }
        // The window's size is the user's: what a page would like to measure must not push it.
        for axis in [NSLayoutConstraint.Orientation.horizontal, .vertical] {
            view.setContentHuggingPriority(.fittingSizeCompression, for: axis)
            view.setContentCompressionResistancePriority(.fittingSizeCompression, for: axis)
        }
        let height = CGFloat(WindowChrome.titleBarHeight)
        let top = view.topAnchor.constraint(equalTo: host.topAnchor, constant: inset)
        self.top = top
        NSLayoutConstraint.activate([
            top, view.bottomAnchor.constraint(equalTo: host.bottomAnchor),
            backdrop.topAnchor.constraint(equalTo: host.topAnchor), backdrop.heightAnchor.constraint(equalToConstant: height),
            strip.topAnchor.constraint(equalTo: host.topAnchor), strip.heightAnchor.constraint(equalToConstant: height),
        ])
        host.layoutSubtreeIfNeeded()
    }

    /// Animated only inside the animation that hides or shows the sidebar, so both take the same time.
    func setInset(_ inset: CGFloat, animated: Bool) {
        self.inset = inset
        if animated { top?.animator().constant = inset } else { top?.constant = inset }
    }
}

/// The title bar's strip over the page. The system would drag the window from anywhere in it, a page's buttons included, as
/// it cannot tell what a Loom view draws; so the strip takes that over: a press on a control goes to the page, and any
/// other drags the window or, doubled, does what the system is set to.
private final class TitleBarStrip: NSView {
    var isControl: (NSPoint) -> Bool = { _ in false }

    override var mouseDownCanMoveWindow: Bool { false }

    override func hitTest(_ point: NSPoint) -> NSView? {
        guard let hit = super.hitTest(point), let superview, !isControl(superview.convert(point, to: nil)) else { return nil }
        return hit
    }

    override func mouseDown(with event: NSEvent) {
        guard let window, !window.styleMask.contains(.fullScreen) else { return }
        guard event.clickCount == 2 else { return window.performDrag(with: event) }
        switch TitleBarDoubleClick(setting: UserDefaults.standard.string(forKey: "AppleActionOnDoubleClick")) {
        case .zoom: window.performZoom(nil)
        case .minimize: window.performMiniaturize(nil)
        case .nothing: break
        }
    }
}

/// The canvas around the pages (`cCanvas` in prelude.loom), seen above one that starts below the title bar.
private final class CanvasView: NSView {
    private static let canvas = NSColor(name: nil) { appearance in
        appearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
            ? NSColor(srgbRed: 0x0B / 255, green: 0x0B / 255, blue: 0x0C / 255, alpha: 1)
            : NSColor(srgbRed: 0xF1 / 255, green: 0xF1 / 255, blue: 0xF4 / 255, alpha: 1)
    }

    override init(frame: NSRect) {
        super.init(frame: frame)
        wantsLayer = true
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    override var wantsUpdateLayer: Bool { true }
    override func updateLayer() { layer?.backgroundColor = Self.canvas.cgColor }
}

/// "Show sidebar" beside the traffic lights: the counterpart of the button in the sidebar's own header.
final class SidebarButton: NSTitlebarAccessoryViewController {
    private let label: String
    private let onPress: () -> Void

    init(label: String, onPress: @escaping () -> Void) {
        self.label = label
        self.onPress = onPress
        super.init(nibName: nil, bundle: nil)
        layoutAttribute = .leading
        isHidden = true
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    override func loadView() {
        let button = NSButton(image: NSImage(systemSymbolName: "sidebar.left", accessibilityDescription: label) ?? NSImage(),
                              target: self, action: #selector(press))
        button.isBordered = false
        button.contentTintColor = .secondaryLabelColor
        button.toolTip = label
        button.setAccessibilityLabel(label)
        button.frame = NSRect(x: 8, y: 3, width: 28, height: 22)
        let holder = NSView(frame: NSRect(x: 0, y: 0, width: 44, height: WindowChrome.titleBarHeight))
        holder.addSubview(button)
        view = holder
    }

    @objc private func press() { onPress() }
}
