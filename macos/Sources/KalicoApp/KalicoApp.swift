import AppKit
import KalicoCore
import SwiftUI

@main
struct KalicoApp: App {
    @State private var model = StatusModel()

    var body: some Scene {
        Window("Kalico", id: MainWindow.id) {
            MainWindow()
                .environment(model)
                .task {
                    model.start()
                    await DebugLaunch.run(model)
                }
        }
        .defaultSize(width: 1180, height: 760)

        MenuBarExtra {
            MenuBarPanel()
                .environment(model)
        } label: {
            MenuBarLabel(model: model)
                .task { model.start() }
        }
        .menuBarExtraStyle(.window)

        Settings {
            SettingsView()
                .environment(model)
        }
    }
}

/// The menu bar title: today's applications against the cap, with a symbol
/// for pause, alerts and engine errors.
struct MenuBarLabel: View {
    let model: StatusModel

    var body: some View {
        let symbol = model.error != nil ? "exclamationmark.octagon"
            : model.status?.isPaused == true ? "pause.circle"
            : (model.status?.totals.alerts ?? 0) > 0 ? "exclamationmark.triangle" : "paperplane"
        if let totals = model.status?.totals {
            Label("\(totals.submittedToday)/\(totals.maxPerDay)", systemImage: symbol)
                .labelStyle(.titleAndIcon)
        } else {
            Image(systemName: symbol)
        }
    }
}
