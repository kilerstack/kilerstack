// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "Kilerstack",
    platforms: [.iOS(.v15), .macOS(.v12), .tvOS(.v15), .watchOS(.v8)],
    products: [
        .library(name: "Kilerstack", targets: ["Kilerstack"]),
    ],
    targets: [
        .target(
            name: "Kilerstack",
            swiftSettings: [.enableExperimentalFeature("StrictConcurrency")]
        ),
        .testTarget(
            name: "KilerstackTests",
            dependencies: ["Kilerstack"],
            swiftSettings: [.enableExperimentalFeature("StrictConcurrency")]
        ),
    ]
)
