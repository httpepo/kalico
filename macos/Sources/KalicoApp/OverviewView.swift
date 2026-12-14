import KalicoCore
import SwiftUI

struct OverviewView: View {
    @Environment(StatusModel.self) private var model
    let status: EngineStatus

    var body: some View {
        let totals = status.totals
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                HStack(alignment: .top, spacing: 16) {
                    Card("Today", symbol: "calendar") {
                        Text("\(totals.submittedToday) of \(totals.maxPerDay)")
                            .font(.system(size: 34, weight: .semibold, design: .rounded))
                            .contentTransition(.numericText())
                        ProgressView(value: Double(min(totals.submittedToday, totals.maxPerDay)),
                                     total: Double(max(totals.maxPerDay, 1)))
                        Text("applications sent on \(status.quota.day) (\(status.timezone))")
                            .foregroundStyle(.secondary)
                    }
                    Card("Applying", symbol: status.isPaused ? "pause.circle" : "play.circle") {
                        if let since = status.pausedSince {
                            Text("Paused").font(.title2.weight(.semibold))
                            Text("since \(since.formatted(date: .abbreviated, time: .shortened))").foregroundStyle(.secondary)
                            if let next = status.next {
                                Text("Next when resumed: \(next.company) — \(next.title)").lineLimit(2)
                            }
                        } else if let next = status.next {
                            Text("Next").foregroundStyle(.secondary)
                            Text(next.company).font(.title3.weight(.semibold))
                            Text(next.title).lineLimit(2)
                        } else {
                            Text("Queue empty").font(.title2.weight(.semibold))
                        }
                        Text("\(totals.queued) in the queue").foregroundStyle(.secondary)
                    }
                    Card("LLM", symbol: "brain") {
                        HStack {
                            Circle().fill(llmColor).frame(width: 8, height: 8)
                            Text(llmState)
                        }
                        LabeledContent("Chat", value: status.llm.chatModel)
                        LabeledContent("Embeddings", value: status.llm.embeddingModel)
                        Text(status.llm.baseURL).font(.caption).foregroundStyle(.secondary).textSelection(.enabled)
                    }
                }
                .fixedSize(horizontal: false, vertical: true)

                Card("Pipeline · \(totals.jobs) jobs", symbol: "line.3.horizontal.decrease") {
                    if totals.byStatus.isEmpty {
                        Text("No jobs yet: run job-engine collect.").foregroundStyle(.secondary)
                    }
                    LazyVGrid(columns: [GridItem(.adaptive(minimum: 190), alignment: .leading)], alignment: .leading, spacing: 8) {
                        ForEach(totals.byStatus, id: \.status) { c in
                            HStack {
                                Text(statusName(c.status))
                                Spacer()
                                Text("\(c.count)").monospacedDigit().foregroundStyle(.secondary)
                            }
                            .padding(.horizontal, 10).padding(.vertical, 6)
                            .background(.quaternary.opacity(0.5), in: .rect(cornerRadius: 6))
                        }
                    }
                }

                HStack(alignment: .top, spacing: 16) {
                    Card("Sources", symbol: "tray.and.arrow.down") {
                        if status.sources.isEmpty {
                            Text("Never collected.").foregroundStyle(.secondary)
                        }
                        Grid(alignment: .leading, horizontalSpacing: 14, verticalSpacing: 6) {
                            ForEach(status.sources) { s in
                                GridRow {
                                    Text(s.source)
                                    Text(s.startedAt, format: .relative(presentation: .named)).foregroundStyle(.secondary)
                                    Text("\(s.fetched) fetched, \(s.inserted) new").monospacedDigit()
                                    if !s.error.isEmpty {
                                        Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                                            .help(s.error)
                                    }
                                }
                            }
                        }
                    }
                    Card("Circuit breakers", symbol: "bolt.shield") {
                        let troubled = status.breakers.filter { $0.isOpen || $0.consecutiveFailures > 0 }
                        if troubled.isEmpty {
                            Label("All adapters healthy", systemImage: "checkmark.circle.fill").foregroundStyle(.green)
                        }
                        ForEach(troubled) { b in
                            VStack(alignment: .leading, spacing: 2) {
                                if let retry = b.retryAt {
                                    Label("\(b.adapter) paused until \(retry.formatted(date: .omitted, time: .shortened))",
                                          systemImage: "pause.octagon.fill").foregroundStyle(.red)
                                } else {
                                    Label("\(b.adapter): \(b.consecutiveFailures) failure\(b.consecutiveFailures == 1 ? "" : "s") in a row",
                                          systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                                }
                                Text(b.lastError).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                            }
                        }
                        Text("\(status.boards.values.reduce(0, +)) company boards · \(status.visaSponsors) H-1B sponsors")
                            .font(.caption).foregroundStyle(.secondary)
                    }
                }
                .fixedSize(horizontal: false, vertical: true)
            }
            .padding()
        }
    }

    private var llmState: String {
        switch model.llmReachable {
        case true?: "Reachable"
        case false?: "Unreachable"
        case nil: "Checking…"
        }
    }

    private var llmColor: Color {
        switch model.llmReachable {
        case true?: .green
        case false?: .red
        case nil: .gray
        }
    }
}

/// SKIPPED_LOW_CONFIDENCE reads "Skipped low confidence".
func statusName(_ status: String) -> String {
    let words = status.lowercased().split(separator: "_").joined(separator: " ")
    return words.prefix(1).uppercased() + words.dropFirst()
}

struct Card<Content: View>: View {
    let title: String
    let symbol: String
    @ViewBuilder let content: Content

    init(_ title: String, symbol: String, @ViewBuilder content: () -> Content) {
        self.title = title
        self.symbol = symbol
        self.content = content()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Label(title, systemImage: symbol).font(.headline)
            content
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .padding()
        .background(.background.secondary, in: .rect(cornerRadius: 12))
    }
}
