import Foundation
import Network
import Testing

@testable import KalicoCore

/// A project folder whose bin/job-engine is the shell script body.
func fakeProject(_ body: String?) throws -> URL {
    let project = FileManager.default.temporaryDirectory.appending(path: "kalico-\(UUID().uuidString)", directoryHint: .isDirectory)
    try FileManager.default.createDirectory(at: project.appending(path: "bin"), withIntermediateDirectories: true)
    if let body {
        let engine = project.appending(path: "bin/job-engine")
        try ("#!/bin/sh\n" + body + "\n").write(to: engine, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: engine.path)
    }
    return project
}

@Suite struct EngineClientTests {
    @Test func statusRunsTheEngineInTheProject() async throws {
        let project = try fakeProject(#"printf '%s\n' "$PWD" "$@" > args.txt; cat '\#(goldenURL.path)'"#)
        let status = try await EngineClient(project: project).status(applications: 25)
        #expect(status.quota.maxPerDay == 20)
        let args = try String(contentsOf: project.appending(path: "args.txt"), encoding: .utf8)
        let lines = args.split(separator: "\n").map(String.init)
        #expect(URL(filePath: lines[0], directoryHint: .isDirectory).resolvingSymlinksInPath() == project.resolvingSymlinksInPath())
        #expect(Array(lines.dropFirst()) == ["status", "--json", "--limit", "25"])
    }

    @Test func commandsPassTheJobID() async throws {
        let project = try fakeProject(#"echo "$@" >> args.txt; echo done"#)
        let client = EngineClient(project: project)
        #expect(try await client.requeue(42) == "done")
        try await client.markApplied(7)
        try await client.pause()
        try await client.resume()
        let args = try String(contentsOf: project.appending(path: "args.txt"), encoding: .utf8)
        #expect(args == "requeue 42\nmark-applied 7\npause\nresume\n")
    }

    @Test func aFailureCarriesTheExitCodeAndOutput() async throws {
        let project = try fakeProject("echo '#9: not requeued: job #9 not found'; echo 'Error: 1 job(s) not requeued' >&2; exit 3")
        await #expect(throws: EngineError.failed(exitCode: 3,
                                                 output: "Error: 1 job(s) not requeued\n#9: not requeued: job #9 not found")) {
            try await EngineClient(project: project).requeue(9)
        }
    }

    @Test func badJSON() async throws {
        let project = try fakeProject("echo 'not json'")
        await #expect {
            try await EngineClient(project: project).status()
        } throws: { error in
            if case .badJSON = error as? EngineError { true } else { false }
        }
    }

    @Test func aMissingBinary() async throws {
        let project = try fakeProject(nil)
        await #expect(throws: EngineError.binaryMissing(path: project.appending(path: "bin/job-engine").path)) {
            try await EngineClient(project: project).status()
        }
    }

    @Test func aHungEngineTimesOut() async throws {
        let project = try fakeProject("sleep 30")
        let started = ContinuousClock.now
        await #expect(throws: EngineError.timedOut(seconds: 0.3)) {
            try await EngineClient(project: project, timeout: .milliseconds(300)).status()
        }
        #expect(ContinuousClock.now - started < .seconds(10))
    }

    /// A status larger than a pipe buffer must not block the engine.
    @Test func largeOutput() async throws {
        let project = try fakeProject("head -c 2000000 /dev/zero | tr '\\0' 'a'; exit 4")
        do {
            try await EngineClient(project: project, timeout: .seconds(20)).pause()
            Issue.record("exit 4 must fail")
        } catch {
            guard case .failed(4, let output) = error else { Issue.record("got \(error)"); return }
            #expect(output.count == 2_000_000)
        }
    }
}

@Suite struct LLMProbeTests {
    @Test func aClosedPortIsUnreachable() async {
        #expect(await LLMProbe.reachable("http://127.0.0.1:9") == false)
        #expect(await LLMProbe.reachable("not a url") == false)
    }

    @Test func anyHTTPAnswerIsReachable() async throws {
        let listener = try NWListener(using: .tcp, on: .any)
        listener.newConnectionHandler = { connection in
            connection.start(queue: .global())
            connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { _, _, _, _ in
                let reply = "HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                connection.send(content: Data(reply.utf8), completion: .contentProcessed { _ in connection.cancel() })
            }
        }
        let ready = AsyncStream<UInt16> { continuation in
            listener.stateUpdateHandler = { state in
                if case .ready = state, let port = listener.port { continuation.yield(port.rawValue); continuation.finish() }
            }
        }
        listener.start(queue: .global())
        defer { listener.cancel() }
        var port: UInt16 = 0
        for await p in ready { port = p }
        #expect(await LLMProbe.reachable("http://127.0.0.1:\(port)"))
    }
}

@Suite struct DatabaseWatcherTests {
    @Test func aWriteToTheWALIsNoticed() async throws {
        let project = try fakeProject(nil)
        let data = project.appending(path: "data")
        try FileManager.default.createDirectory(at: data, withIntermediateDirectories: true)
        try Data("db".utf8).write(to: data.appending(path: "jobs.db"))
        let before = DatabaseStamp(project: project)
        let (events, continuation) = AsyncStream<Void>.makeStream()
        let watcher = try #require(DatabaseWatcher(project: project, latency: 0.1) { continuation.yield() })
        defer { watcher.stop() }
        try await Task.sleep(for: .milliseconds(300))
        try Data("frames".utf8).write(to: data.appending(path: "jobs.db-wal"))
        let noticed = await withTaskGroup(of: Bool.self) { group in
            group.addTask { for await _ in events { return true }; return false }
            group.addTask { try? await Task.sleep(for: .seconds(10)); return false }
            let first = await group.next()!
            group.cancelAll()
            return first
        }
        #expect(noticed)
        #expect(DatabaseStamp(project: project) != before)
    }
}
