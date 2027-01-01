// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaAppCore",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26)],
    products: [.library(name: "PersonaAppCore", targets: ["PersonaAppCore"])],
    dependencies: [.package(path: "../PersonaWire")],
    targets: [
        .target(name: "PersonaAppCore", dependencies: ["PersonaWire"]),
        .testTarget(name: "PersonaAppCoreTests", dependencies: ["PersonaAppCore", "PersonaWire"]),
    ]
)
