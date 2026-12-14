import AppKit
import KalicoCore
import SwiftUI

struct FailedView: View {
    @Environment(StatusModel.self) private var model
    let jobs: [EngineStatus.FailedJob]
    @State private var selection: Int64?
    @State private var confirming: EngineStatus.FailedJob?

    var body: some View {
        if jobs.isEmpty {
            ContentUnavailableView("No failed applications", systemImage: "checkmark.circle")
        } else {
            HSplitView {
                List(jobs, selection: $selection) { f in
                    JobRow(job: f.job, detail: f.afterSubmit ? "after submit" : "\(f.requeues) requeue\(f.requeues == 1 ? "" : "s")")
                }
                .frame(minWidth: 240, idealWidth: 280, maxWidth: 340)
                Group {
                    if let failed = jobs.first(where: { $0.id == selection }) {
                        detail(failed)
                    } else {
                        ContentUnavailableView("Select a job", systemImage: "exclamationmark.triangle")
                    }
                }
                .frame(minWidth: 360, maxWidth: .infinity, maxHeight: .infinity)
            }
            .onAppear { selection = selection ?? jobs.first?.id }
            .confirmationDialog(confirmTitle, isPresented: .init(get: { confirming != nil }, set: { if !$0 { confirming = nil } }),
                                presenting: confirming) { failed in
                Button(failed.afterSubmit ? "Requeue Anyway" : "Requeue", role: failed.afterSubmit ? .destructive : nil) {
                    Task { await model.requeue(failed.id) }
                }
            } message: { failed in
                Text(failed.afterSubmit
                     ? "This one failed after the form was submitted: the company may already have it. Check the mailbox or the ATS first."
                     : "Requeue it once the cause is fixed: the rules are checked again and the daemon applies at its usual pace.")
            }
        }
    }

    private var confirmTitle: String {
        guard let f = confirming else { return "" }
        return "Requeue \(f.job.company) — \(f.job.title)?"
    }

    private func detail(_ failed: EngineStatus.FailedJob) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                JobHeader(job: failed.job)
                if failed.afterSubmit {
                    Label("Failed after submit: the application may have reached the company.",
                          systemImage: "envelope.badge").foregroundStyle(.orange)
                }
                Explanation(title: "Why it failed", text: failed.job.reason)
                Text("Requeued \(failed.requeues) time\(failed.requeues == 1 ? "" : "s")").foregroundStyle(.secondary)
                HStack {
                    Button("Requeue", systemImage: "arrow.uturn.backward") { confirming = failed }
                        .buttonStyle(.borderedProminent)
                    OpenLinkButton(link: failed.job.link)
                }
                .disabled(model.running != nil)
                if let last = model.lastCommand, !last.failed {
                    Text(last.text).font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
                }
                if let path = failed.screenshot {
                    Screenshot(url: model.project.resolvingEnginePath(path))
                }
            }
            .padding()
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}

/// The page when the application failed, from data/logs.
struct Screenshot: View {
    let url: URL

    var body: some View {
        if let image = NSImage(contentsOf: url) {
            VStack(alignment: .leading, spacing: 6) {
                HStack {
                    Text("Screenshot").font(.headline)
                    Spacer()
                    Button("Show in Finder", systemImage: "folder") { NSWorkspace.shared.activateFileViewerSelecting([url]) }
                        .buttonStyle(.link)
                }
                Image(nsImage: image)
                    .resizable()
                    .scaledToFit()
                    .frame(maxHeight: 520)
                    .clipShape(.rect(cornerRadius: 8))
                    .overlay(RoundedRectangle(cornerRadius: 8).stroke(.separator))
                    .onTapGesture(count: 2) { if EngineLinks.canOpen(url) { NSWorkspace.shared.open(url) } }
                    .help("Double-click to open \(url.lastPathComponent)")
            }
        } else {
            Label("Screenshot missing: \(url.path)", systemImage: "photo.badge.exclamationmark").foregroundStyle(.secondary)
        }
    }
}
