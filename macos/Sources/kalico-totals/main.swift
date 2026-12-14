import Foundation
import KalicoCore

// kalico-totals <project>: prints the totals the app shows for the project,
// from the same `status --json` and the same KalicoCore code, one per line.
guard CommandLine.arguments.count == 2 else {
    FileHandle.standardError.write(Data("usage: kalico-totals <project folder>\n".utf8))
    exit(2)
}
let project = URL(filePath: CommandLine.arguments[1], directoryHint: .isDirectory)
do {
    let t = try await EngineClient(project: project).status().totals
    let lines = ["jobs \(t.jobs)", "queued \(t.queued)", "review \(t.review)", "failed \(t.failed)",
                 "submitted_today \(t.submittedToday)", "max_per_day \(t.maxPerDay)", "open_breakers \(t.openBreakers)",
                 "alerts \(t.alerts)"] + t.byStatus.map { "status.\($0.status) \($0.count)" }
    print(lines.joined(separator: "\n"))
} catch {
    FileHandle.standardError.write(Data("kalico-totals: \(error.localizedDescription)\n".utf8))
    exit(1)
}
