import AppKit
import KalicoCore
import SwiftUI

/// The jobs the auditor held for a decision (REVIEW_GEO, GAP_PARTIAL).
struct ReviewView: View {
    @Environment(StatusModel.self) private var model
    let jobs: [EngineStatus.Job]
    @State private var selection: Int64?
    @State private var confirming: EngineStatus.Job?

    var body: some View {
        if jobs.isEmpty {
            ContentUnavailableView("Nothing to review", systemImage: "checkmark.circle",
                                   description: Text("The auditor holds jobs here when the location or a skill gap needs you."))
        } else {
            HSplitView {
                List(jobs, selection: $selection) { j in
                    JobRow(job: j, detail: statusName(j.status))
                }
                .frame(minWidth: 240, idealWidth: 280, maxWidth: 340)
                Group {
                    if let job = jobs.first(where: { $0.id == selection }) {
                        detail(job)
                    } else {
                        ContentUnavailableView("Select a job", systemImage: "eye")
                    }
                }
                .frame(minWidth: 360, maxWidth: .infinity, maxHeight: .infinity)
            }
            .onAppear { selection = selection ?? jobs.first?.id }
            .confirmationDialog(confirmTitle, isPresented: .init(get: { confirming != nil }, set: { if !$0 { confirming = nil } }),
                                presenting: confirming) { job in
                Button("Send Back to the Queue") { Task { await model.requeue(job.id) } }
            } message: { _ in
                Text("The rules are checked again, then the apply daemon applies to it at its usual pace.")
            }
        }
    }

    private var confirmTitle: String {
        guard let j = confirming else { return "" }
        return "Send \(j.company) — \(j.title) back to the queue?"
    }

    @ViewBuilder private func actions(_ job: EngineStatus.Job) -> some View {
        Button("Send Back to the Queue", systemImage: "arrow.uturn.backward") { confirming = job }
            .buttonStyle(.borderedProminent).fixedSize()
        Button("Applied by Hand", systemImage: "hand.raised") { Task { await model.markApplied(job.id) } }
            .help("Records an application you made yourself (job-engine mark-applied).").fixedSize()
        OpenLinkButton(link: job.link).fixedSize()
    }

    private func detail(_ job: EngineStatus.Job) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                JobHeader(job: job)
                Explanation(title: "Why it waits", text: job.reason)
                ViewThatFits(in: .horizontal) {
                    HStack { actions(job) }
                    VStack(alignment: .leading) { actions(job) }
                }
                .disabled(model.running != nil)
                if let last = model.lastCommand, !last.failed {
                    Text(last.text).font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
                }
            }
            .padding()
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}

struct JobRow: View {
    let job: EngineStatus.Job
    let detail: String

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(job.company).font(.headline)
            Text(job.title).lineLimit(1)
            HStack {
                Text(detail)
                Spacer()
                Text(job.postedAt, format: .relative(presentation: .numeric))
            }
            .font(.caption).foregroundStyle(.secondary)
        }
        .padding(.vertical, 2)
    }
}

struct JobHeader: View {
    let job: EngineStatus.Job

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(job.title).font(.title2.weight(.semibold)).textSelection(.enabled)
            Text(job.company).font(.title3)
            HStack(spacing: 12) {
                Text(verbatim: "#\(job.id)")
                Text(statusName(job.status))
                if !job.region.isEmpty { Text(job.region) }
                Text("posted \(job.postedAt.formatted(.relative(presentation: .named)))")
            }
            .foregroundStyle(.secondary)
        }
    }
}

struct Explanation: View {
    let title: String
    let text: String

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title).font(.headline)
            Text(text).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// Opens the application link, the posting, or a mail to the application address.
struct OpenLinkButton: View {
    let link: String

    var body: some View {
        if let url {
            Button("Open Posting", systemImage: "safari") { NSWorkspace.shared.open(url) }
                .help(link)
        }
    }

    private var url: URL? {
        if link.contains("@"), !link.contains("://") { return URL(string: "mailto:\(link)") }
        guard let u = URL(string: link), u.scheme != nil else { return nil }
        return u
    }
}
