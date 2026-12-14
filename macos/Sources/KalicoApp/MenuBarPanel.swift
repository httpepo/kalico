import AppKit
import KalicoCore
import SwiftUI

/// The panel under the menu bar item: today's applications against the cap,
/// the next application, the alerts, pause or resume, and the way to the window.
struct MenuBarPanel: View {
    @Environment(StatusModel.self) private var model
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Text("Kalico").font(.headline)
                Spacer()
                if model.running != nil { ProgressView().controlSize(.small) }
                Button("Refresh", systemImage: "arrow.clockwise") { Task { await model.refresh() } }
                    .labelStyle(.iconOnly).buttonStyle(.borderless)
            }
            if let error = model.error {
                Label(error.localizedDescription, systemImage: "exclamationmark.octagon.fill")
                    .foregroundStyle(.red).fixedSize(horizontal: false, vertical: true)
            }
            if let status = model.status {
                content(status)
            } else if model.error == nil {
                ProgressView("Reading the engine…").frame(maxWidth: .infinity)
            }
            Divider()
            HStack {
                Button("Open Kalico") { open(.overview) }
                Spacer()
                SettingsLink { Image(systemName: "gearshape") }.buttonStyle(.borderless).help("Settings")
                Button("Quit", systemImage: "power") { NSApp.terminate(nil) }
                    .labelStyle(.iconOnly).buttonStyle(.borderless).help("Quit Kalico")
            }
        }
        .padding(14)
        .frame(width: 320)
    }

    @ViewBuilder private func content(_ status: EngineStatus) -> some View {
        let totals = status.totals
        VStack(alignment: .leading, spacing: 4) {
            Text("\(totals.submittedToday) of \(totals.maxPerDay) applications today")
            ProgressView(value: Double(min(totals.submittedToday, totals.maxPerDay)), total: Double(max(totals.maxPerDay, 1)))
        }
        VStack(alignment: .leading, spacing: 2) {
            if let since = status.pausedSince {
                Label("Applying paused since \(since.formatted(date: .omitted, time: .shortened))", systemImage: "pause.circle.fill")
                    .foregroundStyle(.orange)
            } else if let next = status.next {
                Text("Next application").font(.caption).foregroundStyle(.secondary)
                Text("\(next.company) — \(next.title)").lineLimit(2)
            } else {
                Text("Queue empty").foregroundStyle(.secondary)
            }
        }
        if totals.alerts > 0 {
            VStack(alignment: .leading, spacing: 4) {
                Text("\(totals.alerts) alert\(totals.alerts == 1 ? "" : "s")").font(.caption).foregroundStyle(.secondary)
                if totals.review > 0 {
                    Button("\(totals.review) waiting for review", systemImage: "eye") { open(.review) }
                }
                if totals.failed > 0 {
                    Button("\(totals.failed) failed", systemImage: "exclamationmark.triangle") { open(.failed) }
                }
                if totals.openBreakers > 0 {
                    Button("\(totals.openBreakers) adapter\(totals.openBreakers == 1 ? "" : "s") paused by the breaker",
                           systemImage: "bolt.shield") { open(.overview) }
                }
            }
            .buttonStyle(.borderless)
        } else {
            Label("No alerts", systemImage: "checkmark.circle").foregroundStyle(.secondary)
        }
        if model.llmReachable == false {
            Label("LLM unreachable", systemImage: "brain").foregroundStyle(.orange)
        }
        if status.isPaused {
            Button("Resume Applying", systemImage: "play.fill") { Task { await model.resume() } }
                .buttonStyle(.borderedProminent).disabled(model.running != nil)
        } else {
            Button("Pause Applying", systemImage: "pause.fill") { Task { await model.pause() } }
                .disabled(model.running != nil)
        }
    }

    private func open(_ item: SidebarItem) {
        model.section = item
        openWindow(id: MainWindow.id)
        NSApp.activate()
    }
}
