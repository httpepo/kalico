import KalicoCore
import SwiftUI

enum SidebarItem: String, CaseIterable, Identifiable {
    case overview = "Overview", review = "Review", failed = "Failed", applications = "Applications"

    var id: Self { self }

    var symbol: String {
        switch self {
        case .overview: "gauge.with.dots.needle.50percent"
        case .review: "eye"
        case .failed: "exclamationmark.triangle"
        case .applications: "paperplane"
        }
    }
}

struct MainWindow: View {
    static let id = "main"

    @Environment(StatusModel.self) private var model

    var body: some View {
        @Bindable var model = model
        NavigationSplitView {
            List(SidebarItem.allCases, selection: $model.section) { s in
                Label(s.rawValue, systemImage: s.symbol)
                    .badge(badge(s))
            }
            .navigationSplitViewColumnWidth(min: 170, ideal: 190)
        } detail: {
            VStack(spacing: 0) {
                Banners()
                if let status = model.status {
                    switch model.section ?? .overview {
                    case .overview: OverviewView(status: status)
                    case .review: ReviewView(jobs: status.review)
                    case .failed: FailedView(jobs: status.failed)
                    case .applications: ApplicationsView(applications: status.applications)
                    }
                } else if model.error == nil {
                    ProgressView("Reading the engine…").frame(maxWidth: .infinity, maxHeight: .infinity)
                } else {
                    ContentUnavailableView("No status", systemImage: "bolt.horizontal.circle",
                                           description: Text("Kalico shows the engine once job-engine answers."))
                }
            }
            .navigationTitle(model.section?.rawValue ?? "Kalico")
            .navigationSubtitle(subtitle)
        }
        .toolbar {
            ToolbarItemGroup {
                if let running = model.running {
                    ProgressView().controlSize(.small)
                    Text(running).foregroundStyle(.secondary)
                }
                if let status = model.status {
                    if status.isPaused {
                        Button("Resume Applying", systemImage: "play.fill") { Task { await model.resume() } }
                    } else {
                        Button("Pause Applying", systemImage: "pause.fill") { Task { await model.pause() } }
                    }
                }
                Button("Refresh", systemImage: "arrow.clockwise") { Task { await model.refresh() } }
                    .keyboardShortcut("r")
            }
        }
    }

    private var subtitle: String {
        guard let at = model.refreshedAt else { return model.projectPath }
        return "\(model.projectPath) · \(at.formatted(date: .omitted, time: .standard))"
    }

    private func badge(_ s: SidebarItem) -> Int {
        guard let t = model.status?.totals else { return 0 }
        return switch s {
        case .review: t.review
        case .failed: t.failed
        case .overview, .applications: 0
        }
    }
}

/// Engine errors, an unreachable LLM, the pause and the last command's
/// result, above every section.
struct Banners: View {
    @Environment(StatusModel.self) private var model

    var body: some View {
        VStack(spacing: 6) {
            if let error = model.error {
                banner(error.localizedDescription, symbol: "exclamationmark.octagon.fill", tint: .red)
            }
            if let status = model.status, model.llmReachable == false {
                banner("LLM unreachable at \(status.llm.baseURL): matching and cover letters wait until it answers.",
                       symbol: "brain", tint: .orange)
            }
            if let since = model.status?.pausedSince {
                banner("Applying paused since \(since.formatted(date: .abbreviated, time: .shortened)). Collect and match go on.",
                       symbol: "pause.circle.fill", tint: .yellow)
            }
            if let last = model.lastCommand, last.failed {
                banner(last.text, symbol: "xmark.circle.fill", tint: .red)
            }
        }
        .padding(.horizontal)
        .padding(.top, 6)
    }

    private func banner(_ text: String, symbol: String, tint: Color) -> some View {
        Label(text, systemImage: symbol)
            .symbolRenderingMode(.multicolor)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(8)
            .background(tint.opacity(0.15), in: .rect(cornerRadius: 8))
            .textSelection(.enabled)
    }
}
