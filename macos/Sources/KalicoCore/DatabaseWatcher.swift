import CoreServices
import Foundation

/// Calls back when `<project>/data/jobs.db` or its `-wal` file changes.
/// FSEvents coalesces the events of `latency` seconds into one call, which
/// debounces the bursts of writes of a collect or an application.
public final class DatabaseWatcher: @unchecked Sendable {
    private let names: Set<String>
    private let onChange: @Sendable () -> Void
    private var stream: FSEventStreamRef?
    private let queue = DispatchQueue(label: "kalico.database-watcher")

    public init?(project: URL, latency: TimeInterval = 1, onChange: @escaping @Sendable () -> Void) {
        let data = project.appending(path: "data")
        names = ["jobs.db", "jobs.db-wal"]
        self.onChange = onChange
        var context = FSEventStreamContext(version: 0, info: nil, retain: nil, release: nil, copyDescription: nil)
        context.info = Unmanaged.passUnretained(self).toOpaque()
        let callback: FSEventStreamCallback = { _, info, count, paths, _, _ in
            guard let info else { return }
            let watcher = Unmanaged<DatabaseWatcher>.fromOpaque(info).takeUnretainedValue()
            let changed = unsafeBitCast(paths, to: NSArray.self) as? [String] ?? []
            if changed.prefix(count).contains(where: { watcher.names.contains(URL(filePath: $0).lastPathComponent) }) {
                watcher.onChange()
            }
        }
        let flags = UInt32(kFSEventStreamCreateFlagFileEvents | kFSEventStreamCreateFlagUseCFTypes | kFSEventStreamCreateFlagNoDefer)
        guard let stream = FSEventStreamCreate(nil, callback, &context, [data.path] as CFArray,
                                               FSEventStreamEventId(kFSEventStreamEventIdSinceNow), latency, flags)
        else { return nil }
        self.stream = stream
        FSEventStreamSetDispatchQueue(stream, queue)
        guard FSEventStreamStart(stream) else {
            FSEventStreamInvalidate(stream)
            FSEventStreamRelease(stream)
            return nil
        }
    }

    public func stop() {
        guard let stream else { return }
        FSEventStreamStop(stream)
        FSEventStreamInvalidate(stream)
        FSEventStreamRelease(stream)
        self.stream = nil
    }

    deinit { stop() }
}

/// The size and modification time of jobs.db and its -wal file: the app
/// refreshes on a watcher event only when they differ from the last refresh,
/// so the files its own status run touches never start another one.
public struct DatabaseStamp: Equatable, Sendable {
    let db: [Int64]
    let wal: [Int64]

    public init(project: URL) {
        func stamp(_ name: String) -> [Int64] {
            let path = project.appending(path: "data/\(name)").path
            guard let a = try? FileManager.default.attributesOfItem(atPath: path) else { return [] }
            let size = (a[.size] as? NSNumber)?.int64Value ?? -1
            let mod = (a[.modificationDate] as? Date).map { Int64($0.timeIntervalSince1970 * 1e6) } ?? -1
            return [size, mod]
        }
        db = stamp("jobs.db")
        wal = stamp("jobs.db-wal")
    }
}
