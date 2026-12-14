import AppKit
import SwiftUI

/// Debug launch arguments, read once the window appears:
/// `-snapshotDir <folder>` saves a PNG of each section and of the menu bar
/// panel, then quits. The app draws its own views, so this needs no Screen
/// Recording permission; the glass sidebar does not draw this way.
/// `-perform pause|resume|requeue:<id>|mark-applied:<id>` runs the action
/// its button runs, prints the engine's answer and quits (exit 1 on failure).
@MainActor
enum DebugLaunch {
    static let key = "snapshotDir"
    static let performKey = "perform"

    static func run(_ model: StatusModel) async {
        let defaults = UserDefaults.standard
        if let action = defaults.string(forKey: performKey) {
            await perform(action, model)
        } else if let folder = defaults.string(forKey: key) {
            await take(model, into: URL(filePath: folder, directoryHint: .isDirectory))
        }
    }

    static func perform(_ action: String, _ model: StatusModel) async {
        await waitForStatus(model)
        let parts = action.split(separator: ":", maxSplits: 1).map(String.init)
        let id = parts.count == 2 ? Int64(parts[1]) : nil
        switch (parts[0], id) {
        case ("pause", nil): await model.pause()
        case ("resume", nil): await model.resume()
        case ("requeue", let id?): await model.requeue(id)
        case ("mark-applied", let id?): await model.markApplied(id)
        default:
            FileHandle.standardError.write(Data("unknown action \(action)\n".utf8))
            exit(2)
        }
        let result = model.lastCommand ?? ("no answer", true)
        print(result.text)
        exit(result.failed ? 1 : 0)
    }

    private static func waitForStatus(_ model: StatusModel) async {
        for _ in 0..<60 where model.status == nil && model.error == nil {
            try? await Task.sleep(for: .milliseconds(500))
        }
    }

    static func take(_ model: StatusModel, into folder: URL) async {
        try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        await waitForStatus(model)
        try? await Task.sleep(for: .seconds(1)) // the LLM probe
        mainWindow()?.setContentSize(NSSize(width: 1180, height: 760))
        for (i, item) in SidebarItem.allCases.enumerated() {
            model.section = item
            try? await Task.sleep(for: .seconds(1.5))
            if let view = mainWindow()?.contentView?.superview {
                save(view, to: folder.appending(path: "\(i + 1)-\(item.rawValue.lowercased()).png"))
            }
        }
        // The panel's own view, outside the menu bar popover.
        let panel = NSHostingView(rootView: MenuBarPanel().environment(model).background(.background))
        panel.frame.size = panel.fittingSize
        let window = NSWindow(contentRect: panel.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.contentView = panel
        window.backgroundColor = .windowBackgroundColor
        window.setFrameOrigin(NSPoint(x: -10_000, y: -10_000))
        window.orderBack(nil)
        try? await Task.sleep(for: .seconds(1))
        save(panel, to: folder.appending(path: "5-menu-bar.png"))
        NSApp.terminate(nil)
    }

    private static func mainWindow() -> NSWindow? {
        NSApp.windows.first { $0.isVisible && $0.styleMask.contains(.titled) && !($0 is NSPanel) }
    }

    private static func save(_ view: NSView, to url: URL) {
        guard let rep = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { return }
        view.cacheDisplay(in: view.bounds, to: rep)
        try? rep.representation(using: .png, properties: [:])?.write(to: url)
    }
}
