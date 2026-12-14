import Foundation

/// The numbers the app shows. The menu bar, the sidebar badges, the overview
/// and kalico-totals (for scripts/parity.sh) all read them from here.
public struct Totals: Equatable, Sendable {
    /// Jobs in the database, every status.
    public let jobs: Int
    public let byStatus: [EngineStatus.StatusCount]
    public let queued: Int
    public let review: Int
    public let failed: Int
    public let submittedToday: Int
    public let maxPerDay: Int
    public let openBreakers: Int

    /// What waits for a decision: jobs to review, FAILED jobs and open
    /// circuit breakers.
    public var alerts: Int { review + failed + openBreakers }

    public init(_ status: EngineStatus) {
        jobs = status.counts.reduce(0) { $0 + $1.count }
        byStatus = status.counts
        queued = status.queue.count
        review = status.review.count
        failed = status.failed.count
        submittedToday = status.quota.submitted
        maxPerDay = status.quota.maxPerDay
        openBreakers = status.breakers.count(where: \.isOpen)
    }
}

extension EngineStatus {
    public var totals: Totals { Totals(self) }

    /// The next job the daemon applies to (once resumed, when paused).
    public var next: Job? { queue.first }
}

extension URL {
    /// A path the engine printed: relative paths start at the project folder.
    public func resolvingEnginePath(_ path: String) -> URL {
        path.hasPrefix("/") ? URL(filePath: path) : appending(path: path)
    }
}
