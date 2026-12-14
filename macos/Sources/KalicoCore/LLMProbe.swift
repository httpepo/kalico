import Foundation

/// Whether the LLM server answers at the base URL of engine.yaml. Any HTTP
/// answer counts, an error page included: the engine reports the rest.
public enum LLMProbe {
    public static func reachable(_ baseURL: String, timeout: TimeInterval = 3) async -> Bool {
        guard let url = URL(string: baseURL), url.scheme != nil else { return false }
        var request = URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: timeout)
        request.httpMethod = "GET"
        let session = URLSession(configuration: .ephemeral)
        defer { session.finishTasksAndInvalidate() }
        do {
            let (_, response) = try await session.data(for: request)
            return response is HTTPURLResponse
        } catch {
            return false
        }
    }
}
