import Foundation

/// What the app may open from engine data. Job links come from scraped
/// postings, so a posting could carry file://, smb:// or a custom scheme that
/// NSWorkspace would hand to another app.
public enum EngineLinks {
    /// A job link as a URL to open: http and https only, or a mailto link for
    /// an application e-mail address (percent-encoded, so it cannot add a
    /// query). nil for anything else.
    public static func web(_ link: String) -> URL? {
        let link = link.trimmingCharacters(in: .whitespacesAndNewlines)
        if let url = URL(string: link), let scheme = url.scheme?.lowercased() {
            return (scheme == "http" || scheme == "https") && url.host() != nil ? url : nil
        }
        guard link.contains("@"), !link.contains(where: \.isWhitespace) else { return nil }
        var mail = URLComponents()
        mail.scheme = "mailto"
        mail.path = link
        return mail.url
    }

    /// The document types the app opens with their default app; any other
    /// file the engine names is only shown in Finder.
    public static let openableExtensions: Set<String> = ["pdf", "docx", "png"]

    public static func canOpen(_ file: URL) -> Bool {
        file.isFileURL && openableExtensions.contains(file.pathExtension.lowercased())
    }
}

extension EngineError {
    /// The error without the engine's output or paths, for the unified log.
    public var kind: String {
        switch self {
        case .binaryMissing: "binary missing"
        case .failed(let code, _): "engine failed, exit \(code)"
        case .timedOut: "engine timed out"
        case .badJSON: "bad JSON"
        case .unknownSchema(let schema): "unknown schema \(schema)"
        case .launchFailed: "launch failed"
        }
    }
}
