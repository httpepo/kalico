import Foundation

/// The output of `job-engine status --json`, schema 1 (internal/cli/status.go).
/// Every field the engine always writes is non-optional, so a change on the Go
/// side fails decoding here instead of showing a wrong number.
public struct EngineStatus: Decodable, Sendable, Equatable {
    public static let schema = 1

    public let schema: Int
    public let generatedAt: Date
    public let timezone: String
    /// Set while `job-engine pause` holds the apply daemon.
    public let pausedSince: Date?
    public let quota: Quota
    /// Jobs per status, in the engine's display order, zero counts left out.
    public let counts: [StatusCount]
    /// Queued jobs, the next one to apply to first.
    public let queue: [Job]
    /// REVIEW_GEO and GAP_PARTIAL jobs, waiting for a decision.
    public let review: [Job]
    public let failed: [FailedJob]
    /// The latest applications, newest first.
    public let applications: [Application]
    public let sources: [SourceRun]
    public let breakers: [Breaker]
    public let boards: [String: Int]
    public let visaSponsors: Int
    public let llm: LLM

    enum CodingKeys: String, CodingKey {
        case schema, timezone, quota, counts, queue, review, failed, applications, sources, breakers, boards, llm
        case generatedAt = "generated_at"
        case pausedSince = "paused_since"
        case visaSponsors = "visa_sponsors"
    }

    public struct Quota: Decodable, Sendable, Equatable {
        /// The local day the daily cap counts, as 2006-01-02.
        public let day: String
        public let submitted: Int
        public let maxPerDay: Int

        enum CodingKeys: String, CodingKey {
            case day, submitted
            case maxPerDay = "max_per_day"
        }
    }

    public struct StatusCount: Decodable, Sendable, Equatable {
        public let status: String
        public let count: Int
    }

    public struct Job: Decodable, Sendable, Equatable, Identifiable {
        public let id: Int64
        public let status: String
        public let company: String
        public let title: String
        public let score: Double
        public let region: String
        /// The application link, the posting, or the application e-mail.
        public let link: String
        /// Publication time, or first seen when the posting has none.
        public let postedAt: Date
        public let reason: String

        enum CodingKeys: String, CodingKey {
            case id, status, company, title, score, region, link, reason
            case postedAt = "posted_at"
        }
    }

    public struct FailedJob: Decodable, Sendable, Equatable, Identifiable {
        public let job: Job
        public let requeues: Int
        /// The form was submitted before it failed: the application may have
        /// reached the company.
        public let afterSubmit: Bool
        /// The newest screenshot in the logs folder, relative to the project
        /// unless absolute.
        public let screenshot: String?

        public var id: Int64 { job.id }

        enum CodingKeys: String, CodingKey {
            case requeues, screenshot
            case afterSubmit = "after_submit"
        }

        public init(from decoder: any Decoder) throws {
            job = try Job(from: decoder)
            let c = try decoder.container(keyedBy: CodingKeys.self)
            requeues = try c.decode(Int.self, forKey: .requeues)
            afterSubmit = try c.decode(Bool.self, forKey: .afterSubmit)
            screenshot = try c.decodeIfPresent(String.self, forKey: .screenshot)
        }
    }

    public struct Application: Decodable, Sendable, Equatable, Identifiable {
        public let id: Int64
        public let jobID: Int64
        public let company: String
        public let title: String
        public let startedAt: Date
        public let channel: String
        public let status: String
        public let detail: String
        /// Relative to the project unless absolute.
        public let resumePath: String?

        enum CodingKeys: String, CodingKey {
            case id, company, title, channel, status, detail
            case jobID = "job_id"
            case startedAt = "started_at"
            case resumePath = "resume_path"
        }
    }

    public struct SourceRun: Decodable, Sendable, Equatable, Identifiable {
        public let source: String
        public let startedAt: Date
        public let fetched: Int
        public let inserted: Int
        public let error: String

        public var id: String { source }

        enum CodingKeys: String, CodingKey {
            case source, fetched, inserted, error
            case startedAt = "started_at"
        }
    }

    /// The circuit breaker of an applicator adapter: open while pausedAt is
    /// set, until the half-open retry at retryAt.
    public struct Breaker: Decodable, Sendable, Equatable, Identifiable {
        public let adapter: String
        public let consecutiveFailures: Int
        public let pausedAt: Date?
        public let retryAt: Date?
        public let lastError: String

        public var id: String { adapter }
        public var isOpen: Bool { pausedAt != nil }

        enum CodingKeys: String, CodingKey {
            case adapter
            case consecutiveFailures = "consecutive_failures"
            case pausedAt = "paused_at"
            case retryAt = "retry_at"
            case lastError = "last_error"
        }
    }

    public struct LLM: Decodable, Sendable, Equatable {
        public let baseURL: String
        public let chatModel: String
        public let embeddingModel: String

        enum CodingKeys: String, CodingKey {
            case baseURL = "base_url"
            case chatModel = "chat_model"
            case embeddingModel = "embedding_model"
        }
    }
}

extension EngineStatus {
    public var isPaused: Bool { pausedSince != nil }

    /// Parses the output of `status --json`: unknownSchema before any field
    /// of a schema this app does not know is read.
    public static func decode(_ data: Data) throws(EngineError) -> EngineStatus {
        struct Header: Decodable { let schema: Int }
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        let header: Header
        do {
            header = try decoder.decode(Header.self, from: data)
        } catch {
            throw .badJSON(String(describing: error))
        }
        guard header.schema == schema else { throw .unknownSchema(header.schema) }
        do {
            return try decoder.decode(EngineStatus.self, from: data)
        } catch {
            throw .badJSON(String(describing: error))
        }
    }
}
