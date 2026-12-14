import Foundation
import KalicoCore
import Observation
import os

private let log = Logger(subsystem: "com.jobengine.kalico", category: "status")

/// The engine status the app shows, refreshed every `refreshSeconds` and
/// whenever jobs.db changes, and the commands the app sends to the engine.
@MainActor @Observable
final class StatusModel {
    static let projectKey = "projectPath"
    static let refreshKey = "refreshSeconds"
    static let defaultProject = FileManager.default.homeDirectoryForCurrentUser.appending(path: "Developer/Kalico").path

    /// The Kalico folder: bin/job-engine, config/ and data/. A launch argument
    /// `-projectPath <folder>` overrides the saved one for that launch.
    var projectPath: String {
        didSet {
            UserDefaults.standard.set(projectPath, forKey: Self.projectKey)
            restart()
        }
    }

    var refreshSeconds: Int {
        didSet {
            UserDefaults.standard.set(refreshSeconds, forKey: Self.refreshKey)
            restart()
        }
    }

    /// The section the window shows; the menu bar panel opens it on an alert.
    var section: SidebarItem? = .overview

    private(set) var status: EngineStatus?
    private(set) var error: EngineError?
    /// nil until the first probe.
    private(set) var llmReachable: Bool?
    private(set) var refreshedAt: Date?
    /// The command running, shown while the engine works.
    private(set) var running: String?
    /// The output of the last command, or why it failed.
    private(set) var lastCommand: (text: String, failed: Bool)?

    var project: URL { URL(filePath: (projectPath as NSString).expandingTildeInPath, directoryHint: .isDirectory) }
    var client: EngineClient { EngineClient(project: project) }

    private var loop: Task<Void, Never>?
    private var watcher: DatabaseWatcher?
    private var stamp: DatabaseStamp?
    private var refreshing = false

    init() {
        let defaults = UserDefaults.standard
        projectPath = defaults.string(forKey: Self.projectKey) ?? Self.defaultProject
        let seconds = defaults.integer(forKey: Self.refreshKey)
        refreshSeconds = seconds > 0 ? seconds : 10
    }

    func start() {
        guard loop == nil else { return }
        restart()
    }

    private func restart() {
        loop?.cancel()
        watcher?.stop()
        (status, error, llmReachable, stamp) = (nil, nil, nil, nil)
        watcher = DatabaseWatcher(project: project) { [weak self] in
            Task { @MainActor in self?.databaseChanged() }
        }
        let interval = Duration.seconds(max(refreshSeconds, 2))
        loop = Task { [weak self] in
            while !Task.isCancelled {
                await self?.refresh(because: "timer")
                try? await Task.sleep(for: interval)
            }
        }
    }

    private func databaseChanged() {
        guard DatabaseStamp(project: project) != stamp else { return }
        Task { await refresh(because: "jobs.db changed") }
    }

    func refresh(because reason: String = "asked") async {
        guard !refreshing else { return }
        log.info("refresh: \(reason, privacy: .public)")
        refreshing = true
        defer { refreshing = false }
        let client = client
        do {
            let status = try await client.status()
            (self.status, error) = (status, nil)
            llmReachable = await LLMProbe.reachable(status.llm.baseURL)
        } catch {
            self.error = error
            log.error("status: \(error.kind, privacy: .public): \(error.localizedDescription, privacy: .private)")
        }
        stamp = DatabaseStamp(project: client.project)
        refreshedAt = .now
    }

    func pause() async { await command("Pausing") { try await $0.pause() } }
    func resume() async { await command("Resuming") { try await $0.resume() } }
    func requeue(_ id: Int64) async { await command("Sending #\(id) back to the queue") { try await $0.requeue(id) } }
    func markApplied(_ id: Int64) async { await command("Recording #\(id) as applied by hand") { try await $0.markApplied(id) } }

    private func command(_ label: String, _ run: (EngineClient) async throws -> String) async {
        running = label
        do {
            lastCommand = (try await run(client), false)
        } catch {
            lastCommand = (error.localizedDescription, true)
        }
        running = nil
        await refresh(because: label)
    }
}
