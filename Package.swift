// swift-tools-version: 6.0
// The Swift SDK. The manifest sits in the repository root because SwiftPM looks for it there.
import PackageDescription

let package = Package(
    name: "Lens",
    platforms: [.iOS(.v17), .macOS(.v14)],
    products: [
        .library(name: "Lens", targets: ["Lens"])
    ],
    targets: [
        .target(name: "Lens", dependencies: ["CLensZlib"], path: "sdks/swift/Sources/Lens"),
        .target(name: "CLensZlib", path: "sdks/swift/Sources/CLensZlib", linkerSettings: [.linkedLibrary("z")]),
        .testTarget(name: "LensTests", dependencies: ["Lens", "CLensZlib"], path: "sdks/swift/Tests/LensTests"),
    ],
    swiftLanguageModes: [.v6]
)
