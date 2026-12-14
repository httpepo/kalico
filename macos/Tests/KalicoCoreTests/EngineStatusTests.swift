import Foundation
import Testing

@testable import KalicoCore

/// The file the Go test TestStatusJSON writes from its fixture database:
/// decoding it here checks both sides of the contract.
let goldenURL = URL(filePath: #filePath)
    .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
    .appending(path: "internal/cli/testdata/status.golden.json")

func golden() throws -> Data { try Data(contentsOf: goldenURL) }

func date(_ iso: String) -> Date { try! Date(iso, strategy: .iso8601) }

@Suite struct EngineStatusTests {
    @Test func decodesTheGoFixture() throws {
        let s = try EngineStatus.decode(golden())
        #expect(s.schema == 1)
        #expect(s.generatedAt == date("2026-12-13T18:00:00Z"))
        #expect(s.timezone == "America/Sao_Paulo")
        #expect(s.isPaused && s.pausedSince == date("2026-12-13T18:00:00Z"))
        #expect(s.quota == .init(day: "2026-12-13", submitted: 1, maxPerDay: 20))
        #expect(s.counts.map(\.status) == ["QUEUED", "SUBMITTED", "CONFIRMED", "REVIEW_GEO", "GAP_PARTIAL", "REJECTED",
                                           "SKIPPED_RULES", "FAILED"])
        #expect(s.queue.map(\.company) == ["Acme", "Beta", "Gamma"], "the fresh job first, then by score")
        #expect(s.next?.title == "Senior iOS Engineer")
        #expect(s.review.map(\.status) == ["GAP_PARTIAL", "REVIEW_GEO"])
        #expect(s.review.last?.reason == "location: hybrid in Lisbon, relocation not stated")

        let zeta = try #require(s.failed.first { $0.job.company == "Zeta" })
        #expect(zeta.afterSubmit && zeta.requeues == 1)
        #expect(zeta.screenshot == "data/logs/failed-job7-20261213-091000.png")
        let qonto = try #require(s.failed.first { $0.job.company == "Qonto" })
        #expect(!qonto.afterSubmit && qonto.requeues == 2 && qonto.screenshot == nil)

        #expect(s.applications.map(\.company) == ["Iota", "Eta", "Zeta", "Theta"])
        #expect(s.applications[0].channel == "manual" && s.applications[0].resumePath == nil)
        #expect(s.applications[1].resumePath == "data/resumes/Eta_iOS_Engineer.pdf")
        #expect(s.sources.map(\.source) == ["greenhouse", "himalayas"])
        #expect(s.breakers.filter(\.isOpen).map(\.adapter) == ["lever"])
        #expect(s.breakers.first { $0.isOpen }?.retryAt == date("2026-12-14T16:00:00Z"))
        #expect(s.boards == ["greenhouse": 2, "lever": 1] && s.visaSponsors == 2)
        #expect(s.llm == .init(baseURL: "http://127.0.0.1:9", chatModel: "chat-model", embeddingModel: "embedding-model"))
    }

    @Test func totalsOfTheGoFixture() throws {
        let t = try EngineStatus.decode(golden()).totals
        #expect(t.jobs == 12)
        #expect((t.queued, t.review, t.failed, t.openBreakers) == (3, 2, 2, 1))
        #expect(t.alerts == 5)
        #expect((t.submittedToday, t.maxPerDay) == (1, 20))
    }

    @Test func aMissingFieldFailsDecoding() throws {
        var object = try #require(JSONSerialization.jsonObject(with: golden()) as? [String: Any])
        object["quota"] = nil
        let data = try JSONSerialization.data(withJSONObject: object)
        #expect {
            try EngineStatus.decode(data)
        } throws: { error in
            if case .badJSON = error as? EngineError { true } else { false }
        }
    }

    @Test func anotherSchemaIsReportedAsSuch() {
        #expect(throws: EngineError.unknownSchema(2)) {
            try EngineStatus.decode(Data(#"{"schema": 2, "jobs": []}"#.utf8))
        }
    }

    @Test func enginePathsStartAtTheProject() {
        let project = URL(filePath: "/Users/me/Kalico", directoryHint: .isDirectory)
        #expect(project.resolvingEnginePath("data/logs/a.png").path == "/Users/me/Kalico/data/logs/a.png")
        #expect(project.resolvingEnginePath("/tmp/a.png").path == "/tmp/a.png")
    }
}

@Suite struct EngineLinksTests {
    @Test(arguments: ["https://jobs.lever.co/acme/1", "http://boards.greenhouse.io/acme/jobs/2", "HTTPS://acme.com/careers"])
    func webLinksOpen(_ link: String) {
        #expect(EngineLinks.web(link)?.absoluteString == link)
    }

    @Test(arguments: ["file:///Applications/Calculator.app", "javascript:alert(1)", "smb://evil.example/share",
                      "vnc://evil.example", "kalico-evil://run", "mailto:jobs@acme.com", "https:///no-host", "not a link"])
    func otherSchemesDoNot(_ link: String) {
        #expect(EngineLinks.web(link) == nil)
    }

    @Test func anApplicationAddressBecomesAnEncodedMailto() throws {
        #expect(EngineLinks.web("jobs@acme.com")?.absoluteString == "mailto:jobs@acme.com")
        let url = try #require(EngineLinks.web("jobs@acme.com?cc=boss@acme.com&body=hi"))
        #expect(url.scheme == "mailto" && url.query == nil)
        #expect(url.absoluteString == "mailto:jobs@acme.com%3Fcc=boss@acme.com&body=hi")
    }

    @Test func onlyDocumentsOpenWithTheirApp() {
        #expect(EngineLinks.canOpen(URL(filePath: "/p/data/resumes/Acme.pdf")))
        #expect(EngineLinks.canOpen(URL(filePath: "/p/data/logs/failed-job7-20261213-091000.PNG")))
        #expect(!EngineLinks.canOpen(URL(filePath: "/p/data/resumes/Acme.app")))
        #expect(!EngineLinks.canOpen(URL(filePath: "/p/data/resumes/run.command")))
        #expect(!EngineLinks.canOpen(URL(string: "https://acme.com/resume.pdf")!))
    }

    @Test func theLogKindLeavesTheOutputOut() {
        let error = EngineError.failed(exitCode: 3, output: "#9 Acme: /Users/me/Kalico/data/resumes/Acme.pdf")
        #expect(error.kind == "engine failed, exit 3")
        #expect(EngineError.binaryMissing(path: "/Users/me/Kalico/bin/job-engine").kind == "binary missing")
    }
}
