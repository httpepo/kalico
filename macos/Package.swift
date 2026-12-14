// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "Kalico",
    platforms: [.macOS(.v26)],
    products: [
        .executable(name: "KalicoApp", targets: ["KalicoApp"]),
    ],
    targets: [
        // The status JSON of job-engine, the engine client and the totals the app shows.
        .target(name: "KalicoCore"),
        .executableTarget(name: "KalicoApp", dependencies: ["KalicoCore"]),
        .testTarget(name: "KalicoCoreTests", dependencies: ["KalicoCore"]),
    ],
    swiftLanguageModes: [.v6]
)
