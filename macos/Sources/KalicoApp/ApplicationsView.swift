import AppKit
import KalicoCore
import SwiftUI

struct ApplicationsView: View {
    @Environment(StatusModel.self) private var model
    let applications: [EngineStatus.Application]
    @State private var selection: Int64?

    var body: some View {
        if applications.isEmpty {
            ContentUnavailableView("No applications yet", systemImage: "paperplane")
        } else {
            Table(applications, selection: $selection) {
                TableColumn("When") { a in
                    Text(a.startedAt.formatted(.dateTime.day().month(.abbreviated).hour().minute())).monospacedDigit()
                }
                .width(min: 120, ideal: 130)
                TableColumn("Result") { a in Text(statusName(a.status)).foregroundStyle(color(a.status)).help(a.status) }
                    .width(min: 90, ideal: 150)
                TableColumn("Channel", value: \.channel).width(min: 80, ideal: 90)
                TableColumn("Company", value: \.company).width(min: 90, ideal: 140)
                TableColumn("Title", value: \.title).width(min: 120, ideal: 220)
                TableColumn("Detail") { a in Text(a.detail).help(a.detail) }.width(min: 80, ideal: 200)
                TableColumn("Resume") { a in
                    if let url = resume(a) {
                        Button("Show", systemImage: "doc.richtext") { NSWorkspace.shared.activateFileViewerSelecting([url]) }
                            .buttonStyle(.link)
                            .help(url.path)
                    }
                }
                .width(min: 60, ideal: 70)
            }
            .contextMenu(forSelectionType: Int64.self) { ids in
                if let a = applications.first(where: { ids.contains($0.id) }), let url = resume(a) {
                    if EngineLinks.canOpen(url) {
                        Button("Open Resume") { NSWorkspace.shared.open(url) }
                    }
                    Button("Show Resume in Finder") { NSWorkspace.shared.activateFileViewerSelecting([url]) }
                }
            } primaryAction: { ids in
                if let a = applications.first(where: { ids.contains($0.id) }), let url = resume(a), EngineLinks.canOpen(url) {
                    NSWorkspace.shared.open(url)
                }
            }
        }
    }

    private func resume(_ a: EngineStatus.Application) -> URL? {
        a.resumePath.map { model.project.resolvingEnginePath($0) }
    }

    private func color(_ status: String) -> Color {
        switch status {
        case "CONFIRMED": .green
        case "SUBMITTED": .primary
        case "FAILED": .red
        default: .secondary
        }
    }
}
