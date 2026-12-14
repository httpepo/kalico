import Foundation

public enum EngineError: Error, Equatable, Sendable {
    /// bin/job-engine is not in the project folder.
    case binaryMissing(path: String)
    /// The engine exited with a non-zero code; output holds stderr, then stdout.
    case failed(exitCode: Int32, output: String)
    case timedOut(seconds: Double)
    case badJSON(String)
    case unknownSchema(Int)
    case launchFailed(String)
}

extension EngineError: LocalizedError {
    public var errorDescription: String? {
        switch self {
        case .binaryMissing(let path):
            "job-engine not found at \(path): run make build in the project folder."
        case .failed(let code, let output):
            "job-engine failed (exit \(code)): \(output)"
        case .timedOut(let seconds):
            "job-engine did not answer in \(Int(seconds)) s."
        case .badJSON(let detail):
            "job-engine printed a status this app cannot read: \(detail)"
        case .unknownSchema(let schema):
            "job-engine prints status schema \(schema); this app reads schema \(EngineStatus.schema). Update the app."
        case .launchFailed(let detail):
            "job-engine could not start: \(detail)"
        }
    }
}

/// Runs `<project>/bin/job-engine` from the project folder, the way launchd
/// runs it, so the engine finds config/ and data/.
public struct EngineClient: Sendable {
    public let project: URL
    public var timeout: Duration

    public init(project: URL, timeout: Duration = .seconds(60)) {
        self.project = project
        self.timeout = timeout
    }

    public var executable: URL { project.appending(path: "bin/job-engine") }

    /// The engine status with the latest `applications` applications.
    public func status(applications: Int = 50) async throws(EngineError) -> EngineStatus {
        try await EngineStatus.decode(run(["status", "--json", "--limit", String(applications)]))
    }

    /// Sends a FAILED or reviewed job back to the queue.
    @discardableResult
    public func requeue(_ id: Int64) async throws(EngineError) -> String {
        try await text(run(["requeue", String(id)]))
    }

    /// Records an application made by hand.
    @discardableResult
    public func markApplied(_ id: Int64) async throws(EngineError) -> String {
        try await text(run(["mark-applied", String(id)]))
    }

    @discardableResult
    public func pause() async throws(EngineError) -> String {
        try await text(run(["pause"]))
    }

    @discardableResult
    public func resume() async throws(EngineError) -> String {
        try await text(run(["resume"]))
    }

    private func text(_ data: Data) -> String {
        String(decoding: data, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// Runs the engine and returns its stdout.
    @concurrent
    func run(_ arguments: [String]) async throws(EngineError) -> Data {
        guard FileManager.default.isExecutableFile(atPath: executable.path) else {
            throw .binaryMissing(path: executable.path)
        }
        let process = Process()
        process.executableURL = executable
        process.arguments = arguments
        process.currentDirectoryURL = project
        process.standardInput = FileHandle.nullDevice
        let stdout = Pipe(), stderr = Pipe()
        process.standardOutput = stdout
        process.standardError = stderr
        let exited = AsyncStream<Int32> { continuation in
            process.terminationHandler = { continuation.yield($0.terminationStatus); continuation.finish() }
        }
        do {
            try process.run()
        } catch {
            throw .launchFailed(error.localizedDescription)
        }
        // Read both pipes while the engine runs: a full pipe would block it.
        let out = Task.detached { stdout.fileHandleForReading.readDataToEndOfFile() }
        let err = Task.detached { stderr.fileHandleForReading.readDataToEndOfFile() }
        let deadline = timeout
        let running = process
        let watchdog = Task.detached { () -> Bool in
            do { try await Task.sleep(for: deadline) } catch { return false }
            running.terminate()
            return true
        }
        var code: Int32 = -1
        for await status in exited { code = status }
        watchdog.cancel()
        let (output, errors, timedOut) = await (out.value, err.value, watchdog.value)
        if timedOut {
            let c = deadline.components
            throw .timedOut(seconds: Double(c.seconds) + Double(c.attoseconds) / 1e18)
        }
        guard code == 0 else {
            let message = [errors, output]
                .map { String(decoding: $0, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines) }
                .filter { !$0.isEmpty }.joined(separator: "\n")
            throw .failed(exitCode: code, output: message)
        }
        return output
    }
}
